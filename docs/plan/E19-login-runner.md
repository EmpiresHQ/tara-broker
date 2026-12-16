# E19. One login runner, saved push details and owner surfaces

**Executor: CODER**, after E18. Read `contracts.md` and the assigned row. Each CODER row is one branch and one commit under the plan README rules, including Red, Green, Refactor and all four repository checks in addition to **Accept**. Use only synthetic fixtures, the injected clock and local fakes. A listed test file may be created. No live traffic.

## Open questions

- Decision 5 protects the saved login fields. Today a separately learned portal actor ID can itself be the same personal code (`tara/types.go`, contracts §§4, 9, 11). Does the owner also require replacing those existing IDs and redacting independently returned portal data everywhere? That broader change needs an E10/E13 identity and history migration before claiming value-wide redaction. No task below exports saved fields. Do not copy login inputs to identity, grant or audit fields.

## Decisions (owner, 2026-12-16)

The single dashboard owner enters the personal code and optional Mobile-ID phone once. Classic Smart-ID uses the code alone. Mobile-ID requires both. An authorized E16 agent may trigger a supported push directly. Only the phone approval authenticates. Neither a ticket nor an agent supplies contact fields. TARA supports QR and Mobile-ID, never classic. Browser-only offers stay hidden until E22. A local card stays hidden until E17.

The v1 selector change in T7 supersedes the original E16 Mobile-ID wire input. Ship T7 and T8 together. Preserve QR and existing tests for protocol behavior. The old raw-input cases become negative boundary tests, with equivalent positive coverage for stored values.

---

## E19-T1. Expose offers and identify attempts

**Goal** — Give every surface a comparable snapshot and safe cancellation.

**Files:** `tara/broker.go`, `tara/broker_test.go`, `tara/svc.go`, `tara/svc_test.go`, `tara/core.go`, `tara/core_test.go`, `tara/login.go`, `tara/login_test.go`, `tara/broker_contract_test.go`, `tara/taratest/broker.go`, `tara/taratest/broker_test.go`.

**Do**

1. Add the §8 method alias, selection, source, deep-copied Status.Offers, LoginView and CancelAttempt. Retain owner as zero source. Validate selection by binding and method, prefer QR only if advertised. Reject unsupported and ambiguous selection before I/O.
2. Use ID and generation under the service lock. Clear old frame and code on phase change or expiry. Keep old CancelLogin for internal compatibility. Replace the now invalid struct equality at core_test.go:702 with a deep zero-value assertion. Mirror in FakeBroker. Refuse Agent and AutomaticCard until their guards land.

**Tests:** `TestCancelStaleID` leaves replacement intact. `TestViewSnapshots` mutation cannot change capabilities, expired QR vanishes. `TestFakeOfferParity` matches selection, cancellation and unsupported results.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... && sh scripts/check-imports.sh`

**Do not** put credentials, tokens or controller state in a public snapshot.

## E19-T2. Bound authentication transport and completion

**Goal** — Retain one session publication path behind a cancellable runtime.

**Files:** `tara/login.go`, `tara/login_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/login_runtime.go`, `tara/login_runtime_test.go`, `tara/jar.go`, `tara/jar_test.go`.

**Do**

1. Extract completePortal from accept. Build an unpublished session, call CompleteLogin with a scoped client, require principal and usable deadline and publish once inside loginUpdate. Preserve generation guards, prior session state and post-commit discovery.
2. Implement the runtime transport over the attempt jar, with disjoint portal and issuer keys, exact origins, bounded redirects, decoded body limits and an injected-clock five-minute cancellation watcher. Close scopes on every exit. Keep old driver calling shared completion.

**Tests:** `TestLateReplyCannotPublish` cancels between proof and save. `TestLoginBodyLimit` covers decompression and error bodies. `TestPortMismatch` stops at a foreign port. `TestBlockedLoginDeadline` cancels blocked RoundTrip and joins watcher.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara && sh scripts/check-imports.sh`

**Do not** forward form bodies across origins or persist a provider jar.

## E19-T3a. Store the owner’s push details

**Goal** — Add editable, versioned contact data without expanding token access.

**Files:** `store/store.go`, `store/store_test.go`, `store/schema.go`, `store/schema_test.go`, `store/contacts.go`, `store/contacts_test.go`.

**Do**

1. Apply v4 exactly as §9. Add the singleton read, save and clear methods. Validate digits and canonical phone, support code alone and removing the phone. Clear both by erasing values while advancing revision. Protect against stale edits.
2. Use the existing private DB, include only fixed admin event names in the same transaction. No fields in errors, formatting helpers or audit. Reject missing admin setup. Preserve the revision across restart.

**Tests:** `TestContactMigration` starts empty from v3 and reopens private DB. `TestContactClear` removes both, forbids stale resurrection and retains revision. `TestContactValidation` covers bad code, missing code and optional phone. `TestContactAuditRollback` forces failed audit and scans for markers.

**Accept:** `GOPROXY=off go test -race -count=1 ./store && sh scripts/check-imports.sh`

**Do not** add environmental inputs, write cleartext side files or expose a dashboard API read.

## E19-T3b. Edit and clear from the dashboard

**Goal** — Give the owner one protected place to set push details.

**Files:** `dashboard/dashboard.go`, `dashboard/dashboard_test.go`, `dashboard/contacts.go`, `dashboard/contacts_test.go`, `dashboard/auth_test.go`, `dashboard/middleware_test.go`, `dashboard/templates/contacts.html`, `dashboard/templates/layout.html`.

**Do**

1. Add admin-only GET and CSRF-protected POST /login-details with save and clear actions. Link it from the admin layout. Strict bounded form, single values, revision compare, no query parameters. Save replaces the pair. Explain blank phone removes it. Clear needs no existing value echoed.
2. Show only fixed masks or unset, including after validation failure. Empty password-style inputs, no prefilled value, no secret hidden fields, no-store, redirect to clean GET on success. Use a fixed error on invalid data.

**Tests:** `TestContactMasked` scans HTML, redirects, access logs and errors before and after a failed POST. `TestContactAdminOnly` rejects unauthenticated, cross-origin and missing CSRF. `TestEditAndClear` checks replacement, phone removal and reset.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard && sh scripts/check-imports.sh`

**Do not** surface the fields to installer, viewer or tokens.

## E19-T3c. Resolve inputs and serialize browser returns

**Goal** — Deliver only the selected inputs and consume a browser result once.

**Files:** `tara/broker.go`, `tara/broker_test.go`, `tara/login_runtime.go`, `tara/login_runtime_test.go`, `store/sessions.go`, `store/sessions_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/login_continue.go`, `tara/login_continue_test.go`, `tara/svc.go`, `tara/svc_test.go`, `tara/login.go`, `tara/login_test.go`, `tara/taratest/broker.go`, `tara/taratest/broker_test.go`.

**Do**

1. Implement Runtime.Inputs once per selected push, from the owner record by default. Scope by method and revision. Recheck before each transmission of personal data. Implement transactional SaveOwnerLogin and stop stale publication. Permit transient owner values only inside existing Go tests and during the T6–T8 transition. Never accept them for agent or automatic source.
2. Implement Browser, ClaimBrowser and SubmitBrowser with one controller per attempt, bounded launch/result, fresh challenge, source and stage checks. Consume once and wake runner on result, deadline or cancellation. Hide from ordinary views and mirror in fake.

**Tests:** `TestSupplyOnce` reads code only for classic, both for Mobile-ID and neither for QR. `TestClearedDuringPush` refuses late success. `TestConcurrentClaim` gives one winner. `TestOldViewerBlocked` rejects stale nonce after replacement. `TestCancelDuringBrowser` releases waiter.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./store && sh scripts/check-imports.sh`

**Do not** add a public credential entry endpoint or allow a browser to read the contact record.

## E19-T4. Cut over existing TARA logins

**Goal** — Use the provider runner without changing portal verification.

**Files:** `tara/login.go`, `tara/login_test.go`, `tara/login_chain.go`, `tara/login_chain_test.go`, `tara/login_mid.go`, `tara/login_mid_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/login_runtime.go`, `tara/login_runtime_test.go`, `tara/types.go`, `tara/types_test.go`, `tara/core.go`, `tara/core_test.go`, `tara/testsvc_test.go`, `services/health/integration_test.go`, `daemon/daemon_test.go`, `daemon/e2e_test.go`, `providers/govsso/bind_test.go`, `providers/govsso/qr_test.go`, `providers/govsso/mobile_test.go`, `providers/govsso/accept_test.go`.

**Do**

1. Replace the driver with Prepare → Run → Finalize → completePortal. Validate proof against binding and actual landing. Remove old protocol bodies and LoginStart/LoginHosts from required Service. Preserve concrete hooks and test base overrides through explicit test bindings.
2. Port protocol-specific assertions to govsso tests. Keep HTTP, panic, blocking start, cancellation, generation, jar and discovery tests through real core. Snapshot old driver expectations before replacement. Use explicit injected policies for login fixtures.

**Tests:** `TestFinalizeOnce` runs each callback once. `TestProviderSuccessPortalFailure` leaves DB and actor cache untouched. `TestCancelDuringFinalize` ignores late response. `TestExistingTARAFlows` covers both QR and Mobile-ID end to end including SMIT HTTPS upgrade.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && sh scripts/check-imports.sh`

**Do not** remove regression assertions or silently infer TARA for a native service.

## E19-T5a. Validate provider PNG frames

**Goal** — Bound image decoding before any renderer sees bytes.

**Files:** `internal/loginqr/png.go`, `internal/loginqr/png_test.go`, `tara/login_runtime.go`, `tara/login_runtime_test.go`.

**Do**

1. Implement §6 PNG validation. Accept a strict PNG data URI only, enforce decoded bytes and dimensions before full decode, re-encode bounded pixels for display. Store standard Base64 in QRPNG.
2. Enforce revision and FrameUntil from the runtime clock. A missing first image remains pending. Clear a stale image during blocked refresh and on terminal state.

**Tests:** `TestRejectPNGExpansion` checks tiny compressed image with excessive dimensions, invalid Base64, SVG and truncated input. `TestPNGRoundTrip` preserves dark and light pixels. `TestStaleFrame` clears expired image before next response.

**Accept:** `GOPROXY=off go test -race -count=1 ./internal/loginqr ./tara && sh scripts/check-imports.sh`

**Do not** expose provider markup or fetch image URLs.

## E19-T5b. Drive a direct provider

**Goal** — Share dual QR cadence and comparison-code polling across native portals.

**Files:** `providers/direct/direct.go`, `providers/direct/direct_test.go`, `providers/direct/exchange.go`, `providers/direct/exchange_test.go`.

**Do**

1. Implement direct.Bind and phase codecs per §6. Use a fresh Exchange per attempt, Init once, provider-supplied intervals, independent next-frame and status times, no overlap. Poll status first on a tie, skip missed frames and stop immediately on success or rejection.
2. Classic and Mobile-ID have status only after init. Fetch saved inputs once. Require a valid comparison code before proceeding. Reuse typed body data only for verified status routes. Return SessionInJar after explicit success.

**Tests:** `TestFramesAtOneStatusAtThree` checks ordered calls and freshness. `TestTieStatusWins` skips frame after success. `TestClassicNoPhone` confirms no phone field and one push. `TestMobileNeedsBoth` blocks incomplete data. `TestTwoBindingsIndependent` runs same provider for two portals.

**Accept:** `GOPROXY=off go test -race -count=1 ./providers/direct && sh scripts/check-imports.sh`

**Do not** add portal names, timers, storage, direct network or a classic TARA offer.

## E19-T6. Render the selected offer

**Goal** — Display a fresh QR or comparison code on the owner dashboard.

**Files:** `internal/loginqr/render.go`, `internal/loginqr/render_test.go`, `internal/loginqr/terminal.go`, `internal/loginqr/terminal_test.go`, `dashboard/login_flow.go`, `dashboard/login_flow_test.go`, `dashboard/dashboard.go`, `dashboard/dashboard_test.go`, `dashboard/templates/service_login.html`, `dashboard/static/login.js`.

**Do**

1. Centralize link rendering, trusted frame data URI and terminal rendering of actual PNG pixels. Bound output and offer a browser fallback if the terminal cannot faithfully show an image.
2. Build CSRF-protected forms from effective offers. Push buttons use saved details, link to setup when missing and never render inputs here. Preserve one admin login-begin audit. Poll and cancel by exact ID. Stop and clear on expiry, replacement or terminal view.

**Tests:** `TestDashboardOfferMatrix` shows supported methods only. `TestCompareLeadingZero` keeps all four digits. `TestImageNotReencodedAsLink` compares decoded pixels. `TestStaleTab` cannot display or cancel replacement. `TestLoginNoContactEcho` scans HTML and status.

**Accept:** `GOPROXY=off go test -race -count=1 ./internal/loginqr ./dashboard && sh scripts/check-imports.sh`

**Do not** include raw link in dashboard JSON or run remote scripts.

## E19-T7. Constrain the control protocol

**Goal** — Carry method and binding over the owner socket without contact data.

**Files:** `daemon/control.go`, `daemon/control_test.go`, `docs/control-socket.md`, `tara/broker.go`, `tara/broker_test.go`, `tara/login.go`, `tara/login_test.go`.

**Do**

1. Keep four v1 routes and service metadata. Add effective offers. POST accepts method and optional binding only. Reject former phone and id_code keys even when empty. Resolve through core, return fixed setup error when incomplete. Preserve mode, status codes, 4 KiB input and login audit.
2. Add scoped events and DELETE with attempt_id. Require ID on DELETE. Keep legacy QR event reads bound to the initial ID. Stream additive fields per §8, flush on changes, bound line size, omit credentials. Document the paired upgrade.

**Tests:** `TestOldQRClient` receives old QR fields. `TestSocketClassic` proves selectors only and no saved values on wire. `TestSocketRefusesRawInputs` rejects both prior keys. `TestImageEvent` checks PNG and bound. `TestStaleDelete` leaves a new attempt intact.

**Accept:** `GOPROXY=off go test -race -count=1 ./daemon ./tara && sh scripts/check-imports.sh`

**Do not** offer profile CRUD, use contact strings in URLs or send arbitrary upstream errors.

## E19-T8. Select methods in the CLI

**Goal** — Use the same offers and fresh images remotely over SSH.

**Files:** `cmd/tara-brokerd/main.go`, `cmd/tara-brokerd/main_test.go`, `cmd/tara-brokerd/login.go`, `cmd/tara-brokerd/login_test.go`, `README.md`.

**Do**

1. Add -binding and -method, keep -mobile-id alias, default QR only when available. Resolve with GET services. Refuse unsupported choices. Remove raw phone/code stdin path for both terminal and JSON. Point missing configuration to dashboard.
2. Render link or actual PNG on change, compare codes once per change, clear stale output and scope SIGINT to the returned ID. Preserve JSON event forwarding and exit codes. Document intentional break and upgrade pair.

**Tests:** `TestCLIClassicIDOnly` sends selector without any input value. `TestCLIRejectsTARAClassic` makes no POST. `TestTerminalPNG` verifies image handling. `TestJSONEvents` preserves line ordering and fields. `TestInterruptOldAttempt` targets old ID only.

**Accept:** `GOPROXY=off go test -race -count=1 ./cmd/tara-brokerd ./daemon && sh scripts/check-imports.sh`

**Do not** add flags, prompts or environment variables for contact details.

## E19-T9. Group discovery and grants

**Goal** — Keep dozens of portals usable without new per-portal screens.

**Files:** `dashboard/services.go`, `dashboard/services_test.go`, `dashboard/tokens.go`, `dashboard/tokens_test.go`, `dashboard/templates/services.html`, `dashboard/templates/tokens.html`, `dashboard/templates/token_edit.html`, `dashboard/static/style.css`, `dashboard/static/catalog.js`.

**Do**

1. Show enabled services first, preserving E15 warning, pending and expiry details. Group disabled entries under searchable Add a portal by category and stable order, with safe local icons and text fallback.
2. Group grants in the same order. Keep connected principal recheck on creation and preserve dormant grants on edit. No discovery traffic to disabled services. Avoid duplicate controls and cross-portal tool collisions.

**Tests:** `TestFiftyPortals` checks order, grouping, escape and search markup. `TestDisabledNoGrant` detects attempts to grant inactive services. `TestPrincipalChangesDuringEdit` refuses stale saves. `TestDormantGrantPreserved` retains tool limits.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard && sh scripts/check-imports.sh`

**Do not** add portal-specific HTML, dynamic remote assets or the deferred settings table.

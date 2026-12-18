# E19. One login runner, saved push details and owner surfaces

**Executor: CODER**, after E18 and HF1-T1. Read `contracts.md` and the assigned row. Each CODER row is one branch and one commit under the plan README rules, including Red, Green, Refactor and all four repository checks in addition to **Accept**. Use only synthetic fixtures, the injected clock and local fakes. A listed test file may be created. No live traffic.

The [owner's additions](#additions-owner-2026-12-16) at the end override the original rows. Read them before assigning a task.

## Decisions (owner, 2026-12-16)

The broker reuses a known owner’s personal code. The owner adds or confirms a Mobile-ID phone once and supplies a code only if it is missing. Classic Smart-ID uses the code alone. Mobile-ID requires both. An authorized E16 agent may trigger a supported push directly. Only the phone approval authenticates. Neither a ticket nor an agent supplies contact fields. TARA supports QR and Mobile-ID, never classic. Browser-only offers stay hidden until E22. A local card stays hidden until E17.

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

**Files:** `internal/loginqr/render.go`, `internal/loginqr/render_test.go`, `internal/loginqr/terminal.go`, `internal/loginqr/terminal_test.go`, `dashboard/login_flow.go`, `dashboard/login_flow_test.go`, `dashboard/dashboard.go`, `dashboard/dashboard_test.go`, `dashboard/templates/service_login.html`, `dashboard/static/login.js`, `daemon/e2e_test.go`.

**Do**

1. Centralize link rendering, trusted frame data URI and terminal rendering of actual PNG pixels. Bound output and offer a browser fallback if the terminal cannot faithfully show an image.
2. Build CSRF-protected forms from effective offers. Push buttons use saved details, link to setup when missing and never render inputs here. Preserve one admin login-begin audit. Poll and cancel by exact ID. Stop and clear on expiry, replacement or terminal view.

**Tests:** `TestDashboardOfferMatrix` shows supported methods only. `TestCompareLeadingZero` keeps all four digits. `TestImageNotReencodedAsLink` compares decoded pixels. `TestStaleTab` cannot display or cancel replacement. `TestLoginNoContactEcho` scans HTML and status.

**Accept:** `GOPROXY=off go test -race -count=1 ./internal/loginqr ./dashboard && sh scripts/check-imports.sh`

**Do not** include raw link in dashboard JSON or run remote scripts.

## E19-T7. Constrain the control protocol

**Goal** — Carry method and binding over the owner socket without contact data.

**Files:** `daemon/control.go`, `daemon/control_test.go`, `docs/control-socket.md`, `tara/broker.go`, `tara/broker_test.go`, `tara/login.go`, `tara/login_test.go`, `tara/login_continue.go`.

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
2. Group grants in the same order. Keep every catalog service grantable on create and edit regardless of connection or enablement. Preserve dormant grants, selector choices and their tool limits. No discovery traffic to disabled services. Avoid duplicate controls and cross-portal tool collisions.

**Tests:** `TestFiftyPortals` checks order, grouping, escape and search markup. `TestRegistryChoicesAcrossCatalog` keeps the T8e grant-before-connect cases working under grouping. `TestGroupedDormantRules` retains selections on a service state change. `TestDormantGrantPreserved` retains tool limits.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard && sh scripts/check-imports.sh`

**Do not** add portal-specific HTML, dynamic remote assets or the deferred settings table.

---

## Additions (owner, 2026-12-16)

**These additions override the earlier task texts.** Read this section with the assigned row. The prerequisite is the SENIOR patch in `CONTRACTS-delta-E19.md` against the current `docs/plan/contracts.md`. The owner resolved the identity question. There is no value-wide redaction and no migration of actor IDs.

**One person, many portal observations.** The broker learns an Estonian personal code and names once, with evidence per portal and role. A verified principal may supply the owner's code for another provider. A child discovered by health may be matched with the same child reported elsewhere. The second portal must independently establish its own rights and current patient. A match never adds an actor, grant, ability to switch, or authority to send. Keep existing service, principal and actor keys, `as`, medical resource IDs and E10/E13 rules unchanged.

**Who sees what.** The authenticated owner may see names, codes and contact details. Existing granted MCP projections keep their portal-derived identity data. Never copy a foreign portal's names, contact data, list of sources or registry references into an MCP result. No plain identity values in new audit entries, logs, URLs, socket messages or public login pages. No global registry API for agents. Providers receive just the inputs their selected method needs through Runtime.Inputs.

**Queue.** T1 → T2 → T2a–T2f below → amended T3a → amended T3b → amended T3c → T3d → T4 through T8 → T8a–T8e → T9 → T9a → T9b → T10a–T10n. The v4 migration moves to T2a, including the contact table. Schema versions v5–v7 keep their prior owners. Each added row is a separate commit. Original T3a–c retain their IDs and one commit each, with the following replacement instructions.

### Changes to existing rows

- **T3a** keeps its existing Files list and adds `store/identities.go` and `store/identities_test.go`. Replace Do 1 with the §9 contact resolver and save/clear transactions. T2a owns the entire migration and TestContactMigration. Return a unique verified current principal automatically when the singleton is in auto mode. Resolve candidates from stored principals and registry sources together. Match case and digits exactly after the portal’s documented normalization. Multiple candidates require choosing a known owner once on the dashboard. Never choose by name, recency or child relationship. Owner-entered code remains possible when unknown. It never counts as portal evidence. Keep Do 2 and the other original tests. Add `TestOneKnownOwner` (two portals, one code, no input), `TestOwnerAmbiguity` (two principals, zero silent choices), `TestClearSurvivesRediscovery` (manual reset remains off across login and restart), `TestOwnerChangeClearsPhone` and `TestPhoneHintNeedsConfirmation`. Assert no phone submitted on a mere hint.
- **T3b** keeps its Files list, CSRF, revision and clear behavior. Replace the mask-only rule and TestContactMasked. On admin GET use the resolved code and name and show the learned source. If several owners are plausible, show distinct choices by registry reference and name/code. A known code needs no re-entry. A portal phone for that same owner is an optional suggestion. Only an explicit owner save confirms it for Mobile-ID. Offer manual entry for missing details, a way to change owner, and an explicit restore from known identities after clear. No sensitive query strings, hidden copies of saved credentials, reflected invalid values, browser storage or cache. Add `TestAdminPrefillPhoneOnly`, `TestNamesakesRequireSelection`, `TestChangedSelectionRejectsOldPhone` and `TestNoPublicContactEcho`. Preserve the access and edit tests and the original Accept command.
- **T3c** retains the original scope and tests. Resolve the effective contact once per attempt, pass just IDCode for classic and IDCode plus confirmed Phone for Mobile-ID. Keep the revision and selected identity pinned. Recheck both before each transmission of personal data and at publication. A clear, edit or conflicting auto selection stops the old attempt. Add `TestKnownCodeAcrossProviders` and `TestAutoCandidateChangedDuringPush`. The owner-only settings page is the sole browser exception to the earlier no-contact-read instruction.
- **T4, T6–T9** preserve registry recording during cutover. Offer classic as soon as the code is available for that binding. Only Mobile-ID needs a confirmed phone. If the code is known, direct the owner to supply or confirm just the missing phone. Keep the socket and CLI selector-only. Preserve the Group discovery and grants row. T9a below replaces name-based grouping.

---

## E19-T2a. Create and seed the shared registry

**Goal** — Give each known Estonian person one stable local reference without rewriting any existing identity key.

**Files:** `store/schema.go`, `store/schema_test.go`, `store/store.go`, `store/store_test.go`, `store/identities.go`, `store/identities_test.go`, `store/contacts_test.go`.

**Do**

1. Apply the full §9 v4 increment in one migration transaction. Include the contact singleton, its initial mode, all care tables including owner_care and practitioner_refusals, the selector and scope tables and their indexes. Add the registry reads and transaction-local merge helper. Preserve the existing migration sequence, future-version rejection and one-connection discipline.
2. Seed from legacy health, eesti and fines principal rows and health person actor rows using only verified code shapes. Use updated_at and checked_at as available historical evidence, never startup time. A non-self actor stays represented. Do not treat cached switchability as a fresh observation.
3. Retain one person per code plus a source row per portal and role, including source-specific display name and first/last seen. Skip companies, opaque local IDs and unusable observations. Apply §4 deterministic name and time rules. Keep this table across disable, expiry, actor-cache replacement and contact clear.

**Tests:** `TestContactMigration` upgrades fresh and v1–v3 databases to v4 once without changing grant, actor, session or principal keys. `TestSeedOwnerAndChild` distinguishes principal from child and rejects company/local IDs. `TestIdentityMerge` covers two portals, different names, equal times, blank names and out-of-order observations. `TestIdentityMigrationRollback` aborts the whole upgrade on failure.

**Accept:** `GOPROXY=off go test -race -count=1 ./store && sh scripts/check-imports.sh`

**Do not** parse message bodies, audit history, contact fields or token labels into identities.

## E19-T2b. Record verified logins and actor discovery

**Goal** — Keep authentication evidence atomic with the state the broker accepted.

**Files:** `store/sessions.go`, `store/sessions_test.go`, `store/actors.go`, `store/actors_test.go`, `store/identities.go`, `store/identities_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/actors.go`, `tara/actors_test.go`, `tara/identity.go`, `tara/identity_test.go`, `tara/execute.go`, `tara/execute_test.go`.

**Do**

1. Carry a typed person observation in the login save path. Inside the existing loginUpdate publication guard merge the successful CompleteLogin principal in the same SQL transaction as the principal and session. Share this path with later guarded saves. Failed and stale attempts write nothing.
2. Extend ReplaceActors to merge validated person rows inside the cache replacement transaction, using incoming timestamps before preserving prior switch metadata. Derive role from the pinned principal and exact code. A known child is never promoted by a misleading relation label.
3. After successful Current or verified switch read-back on a published session, record the proven subject under the matching generation before invoking the handler. Use the broker clock. With no identity interface, returning the cached principal alone is not a new sighting. No extra HTTP calls.

**Tests:** `TestLoginRegistryAtomic` forces session failure and sees no observation. `TestActorDiscoveryAtomic` refuses partial replacement on duplicate rows. `TestSwitchLearnsChildOnly` records the verified patient without changing owner. `TestStaleGenerationCannotLearn` races disable against a late reply. `TestCacheReadNoNewEvidence` keeps last_seen unchanged.

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./tara/... && sh scripts/check-imports.sh`

**Do not** call a public store method recursively inside a store transaction or change grant semantics.

## E19-T2c. Carry fresh self evidence from existing HTTP responses

**Goal** — Let a parser report verified self data even where Liveness returns only a time.

**Files:** `tara/types.go`, `tara/types_test.go`, `tara/client.go`, `tara/client_test.go`, `tara/observations.go`, `tara/observations_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/refresh.go`, `tara/refresh_test.go`, `tara/expiry.go`, `tara/expiry_test.go`, `tara/recovery.go`, `tara/recovery_test.go`, `tara/execute.go`, `tara/execute_test.go`, `tara/taratest/client.go`, `tara/taratest/client_test.go`, `store/identities.go`, `store/identities_test.go`, `store/sessions.go`.

**Do**

1. Implement §4 ReportSelf as a bounded optional observation on the scoped client. Keep tara.Client.Do unchanged. Stage one normalized self per callback, merging duplicates and refusing contradictions. Supply source and time in core. Never expose a database handle to a plugin.
2. On login carry staged evidence to the unpublished candidate and require agreement with CompleteLogin. For refresh, recovery, confirmation and verified self tools, consume reports only after successful validation under the same current-session guard. Reject an unexpected principal before returning data or accepting liveness. Discard reports on errors, panics, cancellation and stale generations.
3. Use the same path for a supplied owner phone suggestion, stored privately against its verified person. Keep identity publication separate from push authorization. Model the reporter in FakeClient. No work for services without reports.

**Tests:** `TestReportedSelfMatchesPrincipal` covers a successful and a conflicting code. `TestReportedSelfStale` drops a late callback and error response. `TestReportedPhoneNotActive` sees a private suggestion only. `TestReportFakeParity` rejects contradictory reports and expired clients.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./store && sh scripts/check-imports.sh`

**Do not** add userinfo requests, let a tool propose a different patient or persist observations from a rejected login.

## E19-T2d. Connect the existing identity parsers

**Goal** — Reuse real portal responses for the registry without changing MCP identity output.

**Files:** `services/health/identity.go`, `services/health/identity_test.go`, `services/health/service.go`, `services/health/service_test.go`, `services/health/integration_test.go`, `services/eesti/identity.go`, `services/eesti/identity_test.go`, `services/eesti/service.go`, `services/eesti/service_test.go`, `services/fines/service.go`, `services/fines/service_test.go`, `services/fines/tools.go`, `services/fines/tools_test.go`.

**Do**

1. Exercise health CompleteLogin, Current and ListActors through T2b. Preserve the declared Estonian ID namespace, including the verified person OID when using the fallback extension. Keep the active patient and person who authenticated distinct. No scan of clinical records.
2. For eesti, use the existing validated EE plus eleven digits conversion, FullName and citizen guard. Report self on valid authenticated userinfo in liveness, refresh and verified person tool paths. For fines use the authenticated user response and matching person from whoami. Keep explicit null, company and malformed cases distinct.
3. Preserve public actor IDs and existing projected names, including portal-specific spellings. Use fake client assertions for the reporter and ensure status behavior and HTTP counts stay unchanged.

**Tests:** `TestHealthRegistryActors` records self and represented child once each. `TestEestiRegistryUserinfo` merges the same normalized owner and ignores company identity. `TestFinesRegistryUser` ignores anonymous and rejected responses. `TestWhoamiProjectionUnchanged` confirms the existing granted result shape.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health ./services/eesti ./services/fines && sh scripts/check-imports.sh`

**Do not** treat a doctor, company officer or incidental name in returned records as the verified patient.

## E19-T2e. Protect the audit write boundary

**Goal** — Keep requested and verified identities distinguishable without storing plain personal codes in new audit entries.

**Files:** `store/store.go`, `store/store_test.go`, `store/audit.go`, `store/audit_test.go`, `store/identities.go`, `store/identities_test.go`, `router/tools.go`, `router/tools_test.go`, `router/tools_call.go`, `router/tools_call_test.go`, `router/tools_meta_test.go`, `dashboard/audit.go`, `dashboard/audit_test.go`.

**Do**

1. Replace raw actor persistence with §9 audit references at AuditBegin, AuditEvent, AuditFinish and transactional insertAudit. Resolve using the existing transaction. Treat an unrecognized requested ID as unresolved without creating an identity or copying untrusted input. Never trust a client-supplied reference. Preserve empty implicit-self fields and unrelated admin label semantics.
2. Adapt existing store and router expectations for actor columns to test the references using seeded synthetic people. Preserve exact actor checks inside authorization, API results and run hooks. Verify authenticated denials as well as successes. Do not mutate historical audit rows.
3. Include the minimal dashboard lookup of new person references in this commit so the existing audit page tests still pass. Use seeded registry evidence for current rows and direct SQL fixtures for historic plaintext rows. T2f adds the batched lookup and boundary tests.

**Tests:** `TestAuditPersonRefs` checks stable opaque references for two different people and empty implicit self. `TestDeniedUnknownNoIdentity` verifies no registry row or raw input on denial. `TestAuditAllWriters` checks persisted SQL columns for markers across all insert/update paths. `TestGrantAndMCPIDsStayRaw` verifies unchanged granted projections and no change to grant keys.

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./router ./dashboard ./daemon && sh scripts/check-imports.sh`

**Do not** replace actor IDs in principals, actor caches, MCP or grants, or log a reversible encoding of them.

## E19-T2f. Resolve references only for the owner

**Goal** — Keep the authenticated audit page useful for both new and historical rows.

**Files:** `dashboard/audit.go`, `dashboard/audit_test.go`, `dashboard/auth_test.go`, `dashboard/api_test.go`, `daemon/control_test.go`.

**Do**

1. Resolve new references on the admin audit page using a single registry snapshot per page. Render the current display name and code with escaping. Show a fixed unavailable label when an opaque reference is unresolved. Preserve legacy service lookup for historic rows and ordinary administrative labels.
2. Keep URLs, pagination, redirects, logs, setup, installer and control responses free of registry metadata or contact details. Maintain existing, explicitly authorized identity output. Update affected synthetic audit fixtures with two known identities.

**Tests:** `TestAuditKnownReference` resolves the correct namesake on the owner page. `TestAuditLegacyRowsStillReadable` preserves old rows and token labels. `TestAuditLookupFailureSafe` keeps the page usable with no sensitive error text. `TestControlNoRegistryFields` checks both JSON and NDJSON.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard ./daemon && sh scripts/check-imports.sh`

**Do not** create a public lookup endpoint, write plaintext through the audit renderer or rewrite old audit rows.

## E19-T3d. Pin the enrolled person before login

**Goal** — Use the registry for the same-person guard while retaining the service’s original principal and authority.

**Files:** `store/identities.go`, `store/identities_test.go`, `store/sessions.go`, `store/sessions_test.go`, `store/contacts.go`, `store/contacts_test.go`, `tara/login.go`, `tara/login_test.go`, `tara/login_runtime.go`, `tara/login_runtime_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/svc.go`, `tara/svc_test.go`.

**Do**

1. Implement LoginPerson and the private transaction version per §9. Resolve only the service's current authenticated principal with principal evidence from that service. Capture its stable reference and exact principal ID for guarded login. A represented actor or a person seen exclusively elsewhere cannot enroll this service.
2. Implement the shared pre-publication comparison and transactional predicate now. An explicit owner QR enrollment can establish a new identity. A stored owner push must prove the selected code. No guarded attempt learns a new identity, changes the expected one or publishes before the check. Preserve first-use manual setup and the original different-person error.
3. Use synthetic guard tests for future agent and automatic calls. Actual Agent admission remains off until E16-T3c. The later tasks below must consume this same predicate.

**Tests:** `TestPinSameCodeDifferentName` accepts two names for one person. `TestPinNamesakesDiffer` rejects an equal name and different code. `TestChildIsNotOwner` rejects a represented ID and another portal's enrollment. `TestPinChangeBeforeSave` rechecks in the write transaction and leaves prior session, registry and grants unchanged. `TestFirstOwnerEnrollment` accepts authenticated owner setup only.

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./tara/... && sh scripts/check-imports.sh`

**Do not** authorize by name, local patient ID, the global contact record alone or an identity first observed in the attempt being guarded.

### Dormant token permissions (owner, 2026-12-16)

**Configuration never requires connection.** Select any catalog service, including a disabled or never-connected one. Offer SELF, All represented persons and named registry people from all portals, with E10/E13 tool and write controls per selection. Never make the owner type a known code. Named selections match only by verified personal code. All represented persons is dynamic and includes future eligible represented people. It excludes self, organizations and removed or refused actors. Explain that scope explicitly, especially when granting writes.

**Selection and activation are different steps.** The grants page saves the intended rule once. The broker binds it against the service's independently verified principal and local actors when available. SELF can match the authenticated principal without an actor-list API. A child known to health does not become an authorized target patient on a self-only plugin. A name match or identical local patient ID has no effect. Disabling, removing an actor or changing principal leaves the configured rule dormant. Never silently repin an existing token. Use the §9 owner pin and enrollment rules. Connection is irrelevant to form validity.

Insert T8a–T8e after T8 and before T9. T2a owns the entire v4 DDL, including grant_rules, grant_rule_tools and grant_scope. E16-T3a must preserve this representation through atomic access changes. E16-T3c, T3d and T3g must use effective grants and the existing same-person guard. A dormant rule alone cannot start a login. Preserve previous confirmed scope for an authorized same-owner re-login or stored care read while disconnected.

---

## E19-T8a. Persist exact grants and dormant selectors

**Goal** — Round-trip the owner’s intended access independently of portal state.

**Files:** `store/tokens.go`, `store/tokens_test.go`, `store/grant_rules.go`, `store/grant_rules_test.go`, `store/identities.go`, `store/identities_test.go`.

**Do**

1. Extend Grant and store selectors in the §9 v4 tables. Keep legacy exact triples and installer compatibility. GrantsOf returns editable configuration without expansion. Bind to the verified owner or record explicit pending enrollment per §9. Never put special strings into actor IDs.
2. Validate rules, tool rows, identity references and immutable owner selections. Write create/edit, limits and admin audit in one transaction. Preserve pins when replacing a token's grants. Allow nil Tools for all, reject non-nil empty and duplicate selections. A new dormant rule satisfies the existing create-needs-grant rule.

**Tests:** `TestDormantRulesRoundTrip` reopens the store with a disabled service, named person and both symbolic choices. `TestRuleEditRollback` preserves exact rows, pins and limits on failure. `TestRuleRejectsUnknownPerson` rejects forged references. `TestRuleEditNoRepin` prevents reassignment after a different owner connects.

**Accept:** `GOPROXY=off go test -race -count=1 ./store && sh scripts/check-imports.sh`

**Do not** materialize permissions for every known person or require a target principal on save.

## E19-T8b. Bind when the target proves who is present

**Goal** — Activate only the intended principal or represented people and withdraw rights when they disappear.

**Files:** `store/grant_rules.go`, `store/grant_rules_test.go`, `store/sessions.go`, `store/sessions_test.go`, `store/actors.go`, `store/actors_test.go`, `store/identities.go`, `store/identities_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/recovery.go`, `tara/recovery_test.go`, `tara/actors.go`, `tara/actors_test.go`, `tara/core.go`, `tara/core_test.go`.

**Do**

1. Implement EffectiveGrants and ConfirmGrantScope with private transaction helpers for login, recovery, roster replacement and disable. Pin unbound selectors at the first successful human enrollment as specified in §9. Only a matching connected service establishes scope. A trusted self login is enough for SELF. Clear represented readiness before accepting a new generation.
2. Expand a named person by the exact target actor code and registry evidence. Compute all_represented from that principal's current accepted person roster. Do not copy expansion into saved rules. Re-evaluate on discovery, refusal and reconnection. Keep disabled or unconfirmed rules inert.

**Tests:** `TestDormantGrantBindsByPersonalCode` distinguishes same name/different code and same code/different spelling. `TestAllRepresentedGrant` includes a later child and removes departed actors, excluding self, companies and SwitchNo. `TestNewOwnerNoTransfer` retains prior pin on owner change. `TestStaleRosterCannotActivate` blocks a previous generation. `TestGrantReconnect` restores matching scope only.

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./tara/... && sh scripts/check-imports.sh`

**Do not** trust a global relation label, treat SwitchUnknown as proof of successful switching, or let a login request enroll itself.

## E19-T8c. Authorize only resolved targets

**Goal** — Make overlapping rules safe for discovery, queued calls and later agent login.

**Files:** `router/authz.go`, `router/authz_test.go`, `router/token.go`, `router/token_test.go`, `router/tools_call.go`, `router/tools_call_test.go`, `router/tools_meta.go`, `router/tools_meta_test.go`, `router/http_test.go`, `store/grant_rules.go`, `store/grant_rules_test.go`.

**Do**

1. Load effective grants at authentication and reload. Keep unexpanded configuration out of agent data. Use the same per-tool predicate for discovery and execution. Walk all exact matches, permitting a write only when one matching rule independently allows that named write. Never combine unrelated read and write bits.
2. Keep the exact current principal and verified subject checks in Run. Preserve expiry and revocation behavior. Ensure anyGrantMayCall never turns a dormant rule into a service-wide permission. Keep the existing installer path unchanged.

**Tests:** `TestDormantInvisibleToMCP` blocks discovery and calls before enrollment. `TestRuleOverlapNoWriteEscalation` combines all-read with one named write. `TestRemovedActorWhileQueued` denies before handler execution. `TestEffectiveGrantReload` removes a revoked or unbound scope.

**Accept:** `GOPROXY=off go test -race -count=1 ./router ./store && sh scripts/check-imports.sh`

**Do not** expand grants based on an agent-supplied name or trust a cached tools/list response.

## E19-T8d. Build the catalog and registry grant form model

**Goal** — Generate and validate choices without consulting target availability.

**Files:** `dashboard/grant_rules.go`, `dashboard/grant_rules_test.go`, `dashboard/tokens.go`, `dashboard/tokens_test.go`, `dashboard/people.go`, `dashboard/people_test.go`.

**Do**

1. Build a shared new/edit model from the full compiled portal catalog including disabled services, declared tools and KnownIdentities. Offer the two symbolic options even with zero people. Label named choices with escaped name and personal code. Distinguish selected scope, dormant reason and current activation. No target Actors or connected-principal gate.
2. Add a strict selector decoder with catalog, registry, pin, tool and write validation, and a digest over the editable choices and saved settings. Reject forged person references, substituted service/tool pairs, write without corresponding use and genuine stale edits. A change of connection state alone leaves the form valid. Stage the model for T8e.

**Tests:** `TestEveryCatalogServiceSelectable` covers disconnected fines, disabled eesti and an empty registry. `TestGrantFormKnownElsewhere` picks a person learned from a different service. `TestRuleFormRejectsForgery` checks selectors and tools. `TestStatusChangeDoesNotInvalidateForm` allows an intervening connect or disconnect.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard && sh scripts/check-imports.sh`

**Do not** send personal codes in URLs, use a portal-local person ID as a form key, or perform a login.

## E19-T8e. Wire New token and Edit token to dormant rules

**Goal** — Let the owner save up-front access and inspect exactly what will activate.

**Files:** `dashboard/dashboard.go`, `dashboard/dashboard_test.go`, `dashboard/tokens.go`, `dashboard/tokens_test.go`, `dashboard/grant_rules.go`, `dashboard/grant_rules_test.go`, `dashboard/people.go`, `dashboard/people_test.go`, `dashboard/api_test.go`, `dashboard/templates/layout.html`, `dashboard/templates/tokens.html`, `dashboard/templates/token_edit.html`, `dashboard/templates/token_created.html`, `dashboard/static/style.css`, `daemon/e2e_test.go`.

**Do**

1. Wire both forms, including the grant-form partial in layout.html. Remove the Connect this service first branch and its positive assertion in TestTokensPageForm. Preserve CSRF, one-time token display, stale-edit defenses, validation redisplay and E13 tool selection. Show a clear dormant label and the scope including future represented people. Preserve or explicitly remove hidden legacy grants.
2. Replace the prior connected-only and principal-race creation tests with successful saves across state changes and negative tests for forged registry choices, stale rule edits and unauthorized execution. Retain tests for old exact forms where applicable. E16-T3b adds the independent MayLogin control later.

**Tests:** `TestGrantBeforeConnect` creates a scoped token for a disabled never-used service, proves no access after save or enable alone, connects and verifies only the matched person can be used without editing, then denies an unmatched person. `TestAllRepresentedGrantUI` saves both symbolic choices without an enrolled person. `TestDormantEditPreservesLimits` checks removed and re-added service options. `TestNoConnectFirstText` asserts the obsolete instruction is absent on both pages.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && sh scripts/check-imports.sh`

**Do not** make saving depend on Status/Actors success, silently change a selected principal or send traffic to a disabled portal.

---

## E19-T9a. Match people across portal grant views

**Goal** — Group an owner or child by verified identity and preserve each portal’s own authorization.

**Files:** `dashboard/people.go`, `dashboard/people_test.go`, `dashboard/tokens.go`, `dashboard/tokens_test.go`, `dashboard/services.go`, `dashboard/services_test.go`, `dashboard/templates/layout.html`.

**Do**

1. Add an internal person reference to grantView and resolve it only after local principal/actor lookup. Change groupByPerson from the displayed name plus relation key to the known person reference. For unknown, company or unverified actors use the exact service, principal and actor triple. Group dormant named rules by their saved registry reference. Keep symbolic SELF and all_represented selections distinct by owner pin and selector, with no fabricated local IDs. Do not activate grants while grouping.
2. Show each service's own relation and permissions. When relations differ show them beside the corresponding service. Resolve blank names from the registry on owner pages. Keep the existing per-service checkbox values, connected-principal recheck and token save semantics.

**Tests:** `TestNamesakesSeparate` keeps two children with the same name distinct. `TestChildAcrossPortals` groups different spellings and CHILD1/CHILD2 labels but retains two independent grants. `TestLocalPatientIDsStaySeparate` blocks equal local IDs. `TestDormantRegistryMatchNoRights` adds no selectable actor.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard && sh scripts/check-imports.sh`

**Do not** infer a family relationship on another service or enable a ward operation in the self-only portals.

## E19-T9b. Prove identity reuse end to end

**Goal** — Demonstrate that one successful login supplies a second provider without widening data access.

**Files:** `daemon/e2e_test.go`, `daemon/identity_test.go`.

**Do**

1. Use the local fake stack, synthetic clock and temp store. Enroll a principal with a child on one portal. Authenticate to a second fake portal with a different provider using the same code. Verify only the confirmed phone is needed for Mobile-ID. Reopen, clear and reselect. Include a same-name different person and a rejected login.
2. Use a child-only token and a separate self token to check list_services, describe_service and call. Inspect audit storage, logs, URLs, socket and browser responses. Assert grant-limited identity data survives, with no cross-portal enrichment or credentials. Keep E16 agent-specific integration in its later tasks.

**Tests:** `TestOwnerReuseSecondProvider` checks one registry identity, two principal sources and no repeated entry. `TestRepresentedMatchNeedsLocalGrant` denies a child without a local grant or portal support. `TestIdentityBoundaries` checks opaque audit and unchanged granted subject ID. `TestReopenClearAndRestore` preserves learned identities without restarting a cleared push.

**Accept:** `GOPROXY=off go test -race -count=1 ./daemon && sh scripts/check-imports.sh`

**Do not** contact a service, use the running daemon or seed the registry from the agent's arguments.

### Later rows that use this contract

These are acceptance changes within the named commits, not extra implementation in E19. The files listed here are already in those rows. Apply the corresponding §4, §8 and §9 rules when these APIs land.

- **E16-T3a, T3c, T3d and T3h**. CanLogin joins current service enrollment to the registry and the effective principal-bound grant per T8b. In T3b save MayLogin without requiring connection. Preserve the selector form and pins. T3c captures the reference for the starter, compares on every join and passes it into SaveAgentLogin. T3d verifies the pinned person with both authorizations on each viewer access. Add `TestAgentPinRejectsKnownChild` and `TestAgentRevokedBeforeIdentityCommit` in `tara/login_finish_test.go` and `TestAgentPushUsesLearnedOwner` in `daemon/e2e_test.go`. Check one push on compatible joins, three authorized calls per service per ten minutes, unchanged owner and no registry pollution on refusal.
- **E17-T3b**. Keep the service's enrolled card_owner key. Resolve it through the same registry guard before signing and again before automatic publication. Extend `TestAutoWrongPrincipal` in `tara/login_finish_test.go` for another known person. A registry entry alone never enables card use.
- **E20-T8 and T9a**. Use VerifySelf reports through the existing guarded observation path and preserve principal/subject separation. Add a mismatched patient with a known global code to `tara/identity_test.go`. E20-T9b’s write harness must assert the opaque verified actor reference, while the granted MCP subject remains unchanged.
- **E21-T3a**. In the plugin's `service.go` and `service_test.go`, use verified context evidence for principal and representerPerson. A successful self case may collapse matching codes into one person. Never assign the patient's code to a different representative. Distinct roles must be independently proven and permitted before committing either observation. For the current self-only scope refuse a mixed or ambiguous session without recording or granting it. Add `TestContextIdentityRoles`.
- **E22-T7a**. In that plugin's `service.go` and `service_test.go`, use `loggedInUser.personalCode`, firstName and surname, and offer a verified self's valid phoneNumber only as an unconfirmed suggestion. Keep personId scoped to the patient API. Add `TestCertificOwnerAndPhoneHint` and `TestPersonIDNeverMatchesCode`. No re-entry requirement is added to a provider. Use the newer verified headless classic binding described in the owner’s E22 addendum. Do not infer Mobile-ID verification from it.

### Care relations and platform lookup (owner amendment, corrected 2026-12-16)

**The current family doctor has no expiry.** Only a verified different practitionerCode from Health closes an assignment. A reconnect, a failed request, a different practice, a target portal hint and the passage of time cannot close it. Retain the old practice and platform for finding previous conversations. `care_team` always answers immediately from the store, including while Health is disconnected. It reports `last_checked_at` and never reads a portal first, even after months.

**Source and prerequisite.** Run HF1-T1 before E19. Health is primary for SELF and represented people alike. Use the practitioner part of `overview` as the reference shape. Both `overview` and `profile` observe that same part after HF1 per-part classification, with no extra request. Connect and daily passes each use just one GET `/api/settings/practitioner` per eligible actor with the usual Accept version 2.0 and verified subject header. Reuse the same decoder for `result` in all four paths. Keep organizationName, organizationRegCode, practitionerName, practitionerCode, practitionerListName and platform.name/code/url as in HF1. Normalize the URL to a host for storage. Ignore contacts and insurance. HF1 owns projection and refusal fixes.

**Evidence for SENIOR and fixtures, 2026-12-16.** Owner observations show practice names in the overview practitioner part for all three children. The old projection omitted platform. A failed whole profile does not identify which part was denied. The observed SELF platform was Certific OÜ with bare host `www.perearst24.ee` and no projected platform code. The public perearst24 list (`GET /api/prm/public/clinic`) suggests “Oma Tervis Perearstikeskus” for Oma tervis OÜ. The e-Perearstikeskus list (`GET /egp_core/rest/get-padi-institutions/`) suggests Perekliinik OÜ at Pelgulinna and Kiili. Use these as examples of aliases and multiple branches for synthetic fixtures only. No person-to-clinic links in fixtures. Neither list proves a patient relationship, registry number or plugin mapping. No directory fetch by the broker or CODER. SENIOR must verify exact practice numbers and unambiguous platform coverage independently before adding production claims.

**Lookup.** Match a declared exact normalized platform host first. Only if it has no match try the exact eight-digit organizationRegCode against independently verified practice claims. A host wins even when a registration points elsewhere. Keep platform codes as optional evidence only. No name, substring, local clinic ID, branch, or platform code becomes a routing key. Distinguish an unknown assignment from a known assignment whose platform is unknown to the broker. Keep each historical route independently matchable.

**Exceptional fallback.** Only a practitioner-specific refusal classified by HF1 on a live session for that verified subject can enable an owner statement. An unrelated denial, missing field, failed switch, dead session, or unknown platform never qualifies. Keep an existing Health assignment. With no assignment return unknown until a valid observation or explicit owner entry. T10l–T10n implement the owner option. Provider evidence can later supplement a confirmed refusal only after independent proof of representation, membership and identifier mapping. The initial self-only plugins expose no child lookup. No guessed GP or automatic follow-up request.

**How agents use it.** Call `call` with `{"service":"health","tool":"care_team","as":"<granted actor ID>","args":{}}`. Omit `as` for self. This is a separate E13 read permission. The router returns the current GP, practice, platform, match, limited plugin availability, tools granted for that patient, history and dates. A match guides the next explicit call. It never logs in, switches the target portal, selects a conversation, sends, or grants anything. A represented child may have a matched platform and zero permitted target tools. Never fall back to the parent's tools.

**Order.** T2a includes the care tables in v4. T10a verifies its schema against those existing tables and never adds another migration. Do T10a–T10n below after T9b. Each is one commit. Keep the existing fake clock patterns. The daily job runs only to notice changes. E20 must preserve it separately from Renew, Probe, Passive and the auth cap. E21 and E22 add their own declarations and hint hooks locally.

---

## E19-T10a. Keep open-ended GP assignments and past practice routes

**Goal** — Record each verified observation atomically without inventing end dates.

**Files:** `store/care.go`, `store/care_test.go`, `store/identities.go`, `store/identities_test.go`.

**Do**

1. Use the v4 tables from T2a. Implement §9 RecordCare and CareHistory. Resolve the person's registry reference from verified evidence. Check source enrollment and represented membership within the transaction. Lock by the existing store transaction. Use one current assignment per person/source. Reject older observations and handle equal-second changes in serialized order.
2. For unchanged GP and route advance last_checked_at and last_seen, preserve first seen and changed_at, clear the matching hint. For a different GP close the old interval at its previous last positive observation, open a new interval and route, set changed_at to detection time. For a changed practice or platform under the same GP append a route within that assignment. Never discard historical routes.
3. Return current and descending previous routes as whole items with bounded history paging. First observation has no change notice. No age test. Missing authoritative evidence leaves the old rows untouched.

**Tests:** `TestOpenEndedGP` advances fake time by months and retains NULL valid_to. `TestCareTransition` preserves prior last seen and new detection time. `TestPracticeMoveSameDoctor` changes route only. `TestCareABAReturn` retains three distinct periods. `TestCareWriteRollback` rolls back both rows on insert error. `TestCarePerPatient` separates parent and child.

**Accept:** `GOPROXY=off go test -race -count=1 ./store && sh scripts/check-imports.sh`

**Do not** overwrite old assignments, use insuredUntil as validity, or create a person from a practice number.

## E19-T10b. Validate platform ownership

**Goal** — Make platform routing deterministic across the entire compiled catalog.

**Files:** `tara/platform.go`, `tara/platform_test.go`, `tara/core.go`, `tara/core_test.go`, `tara/policy.go`, `tara/policy_test.go`, `service/manifest.go`, `service/manifest_test.go`, `catalog/catalog_test.go`.

**Do**

1. Add nested Manifest.Policy.Platforms with Hosts, optional Codes and PracticeRegCodes. Implement §6 host extraction and deterministic matching in tara. No HTTP, DNS or redirect. Initialize the same index on the core from Options.Policies. Compile and freeze a claims index using all plugins, even disabled ones. Reject duplicate claims and never give claims authority over HTTP origins.
2. Support bare DNS host strings and absolute HTTPS URLs. Try the lowercased exact host aliases first, then an exact unique eight-ASCII-digit practice registration if no host matched. Retain leading zeroes. Return the winning key kind. Keep unclaimed platforms unmatched. Validate optional platform codes for uniqueness as metadata only. Programmatic tests use synthetic declarations only.

**Tests:** `TestPlatformHostExact` covers uppercase, path removal, bare host and lookalikes. `TestUnsafePlatform` refuses userinfo, unexpected ports and deceptive host forms. `TestClaimCollision` rejects aliases and codes including on disabled plugins. `TestPlatformHostWins` chooses the host over a different practice claim. `TestPracticeRegFallback` covers absent and unrecognized hosts, leading zeroes, malformed and duplicate registrations. `TestNameOnlyUnknown` ignores alias, branch and platform code alone. `TestClaimsFrozen` prevents later manifest mutation.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara ./service ./catalog && sh scripts/check-imports.sh`

**Do not** infer claims from a practice name, strip www automatically, follow an observed URL or use the fixture code for a real plugin.

## E19-T10c. Bind care observations to the verified operation

**Goal** — Record practitioner evidence under the actual patient and active generation.

**Files:** `tara/types.go`, `tara/types_test.go`, `tara/client.go`, `tara/client_test.go`, `tara/care.go`, `tara/care_test.go`, `tara/execute.go`, `tara/execute_test.go`, `tara/svc.go`, `tara/svc_test.go`, `tara/taratest/client.go`, `tara/taratest/client_test.go`.

**Do**

1. Implement §6 CareSource and the scoped observation sink via the same client pattern as ReportSelf. Supply generation, current principal, verified op.Subject and source exclusively in core. Enable reporting only for the registered source. Preserve separate state for each callback. Reject expired clients, unauthenticated data or an unsettled subject.
2. Commit validated practitioner observations promptly under the current generation. A later unrelated contact-details failure cannot erase an accepted observation. A store failure follows normal storage handling. Mirror capture and refusal in the fake.

**Tests:** `TestReportCareBindsSubject` stores a child observation under the child only. `TestLateCareRejected` races disable and a callback. `TestCareSinkScopes` rejects other services and closed clients. `TestCareSurvivesLaterReadFailure` preserves a valid earlier observation.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./store && sh scripts/check-imports.sh`

**Do not** let a plugin supply the patient code, choose a source or access store directly.

## E19-T10d. Observe Health practitioner reads

**Goal** — Use HF1 overview practitioner data for everyone and the same parser on all four observation paths.

**Files:** `services/health/care.go`, `services/health/care_test.go`, `services/health/tools.go`, `services/health/tools_test.go`, `services/health/tools_profile.go`, `services/health/tools_profile_test.go`, `services/health/tools_overview.go`, `services/health/tools_overview_test.go`.

**Do**

1. Use the existing fixture read-only. Add a private practitioner decoder in care.go. Read practitionerCode, practitionerName, practitionerListName, organizationRegCode as eight digits, organizationName and platform code/name/host. Missing optional platform is unknown. Refuse ambiguous, wrong-type or incomplete GP/practice evidence for history. Preserve both HF1 projections. Normalize platform.url with tara.PlatformHost and accept a missing platform.code.
2. Give only the practitioner portalCall in overview and profile an observation callback on successful shape validation. Consume the same fields HF1 projects even when a sibling part is refused. Add the optional CareSource method to fetch only the practitioner for the passed verified op.Subject using the same codec. No extra reads in either existing tool.

**Tests:** `TestPractitionerObservation` checks all HF1 fields and dropped contacts. `TestChildPractitionerBothTools` covers a valid child practitioner plus a denied ehic or contact-details, missing platform code and bare host. `TestProfileReportsWithoutExtraGET` preserves three original calls and output. `TestOverviewReportsOnce` preserves six calls and projection. `TestMalformedPractitionerNoChange` includes null and denial. `TestCareReadOneGET` checks path, Accept and the child's header.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health && sh scripts/check-imports.sh`

**Do not** hardcode fixture codes, save full URLs or treat an unrecognized doctor as evidence of termination.

## E19-T10e. Run a safe one-person background check

**Goal** — Reuse health's exclusive worker and identity switching for a single practitioner read.

**Files:** `tara/care.go`, `tara/care_test.go`, `tara/actors.go`, `tara/actors_test.go`, `tara/identity.go`, `tara/identity_test.go`, `tara/execute.go`, `tara/execute_test.go`, `tara/svc.go`, `tara/svc_test.go`, `tara/care_worker_test.go`.

**Do**

1. Implement a worker-local operation on a current session implementing CareSource. Snapshot the principal and eligible actor at execution, enforce normal operation, switch, dirty, expiry and reserve checks. Reuse ensureSubject and verify the actual actor before requesting data. Respect SwitchNo, unsettled state, shutdown and generation. Never enqueue Run from inside its own worker.
2. Perform one practitioner GET at most with a bounded context. Persist cookie changes and switch state. Apply normal expiry confirmation for 401/403. No extra extension, retry loop or login on failure. Audit a fixed maintenance event with opaque actor reference only. Use the existing policy for leaving the last verified subject and rechecking the next operation.

**Tests:** `TestCareWorkerChild` checks switch and read-back before one GET. `TestCareWorkerRefusal` verifies no data request after denial. `TestCareWorkerBudget` refuses a short or dirty session without refreshing. `TestCareWorkerCancel` prevents a late commit. `TestCareAuditNoMedicalFields` inspects synthetic audit and logs.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... && sh scripts/check-imports.sh`

**Do not** run concurrent requests on one jar, restore an assumed patient or reset the lifetime from this read.

## E19-T10f. Schedule change detection on connection and daily

**Goal** — Check all reachable people once per connection and once per subsequent day while connected.

**Files:** `tara/worker.go`, `tara/worker_test.go`, `tara/svc.go`, `tara/svc_test.go`, `tara/care.go`, `tara/care_test.go`, `tara/actors.go`, `tara/actors_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/recovery.go`, `tara/recovery_test.go`, `tara/core.go`, `tara/core_test.go`, `tara/expiry.go`, `tara/expiry_test.go`, `tara/care_worker_test.go`, `services/health/integration_test.go`, `daemon/e2e_test.go`.

**Do**

1. Arm a single generation-bound pass on each real transition into connected, including successful recovery. After discovery walk the principal and distinct verified eligible actors. If discovery fails, check only the independently proved principal. Refresh the actor list from the current authorized cache at daily scheduling. A newly discovered eligible person can join the pass once.
2. Add a low-priority actCare slot distinct from actExpire. Check one actor per turn, yield to expiry, recovery, maintenance, discovery and queued work. Integrate the earliest due time with waitUntil and signal. Anchor the next background pass 24 h from the prior pass. No timer for disconnected or non-source sessions, no backlog replay, no extra pass on normal refresh or manual rediscovery. Drop work on generation loss. Connect and user reads are independent of the daily allowance.
3. Preserve existing integration assertions about switch and data order by isolating setup traffic with the fake clock and request snapshots. No new required portal on an ordinary service.

**Tests:** `TestConnectCarePass` checks the principal and three children once each, excluding a separate SwitchNo actor. `TestDailyCarePass` uses AdvanceUntil at 24 h and Never before due with a long synthetic session. Assert one practitioner GET per eligible actor per pass and identical evidence across overview, profile, connect and daily paths. `TestDailyJumpDoesNotCatchUp` produces one pass after several missed days. `TestCareOfflineNoTraffic` covers expiry, disabled, shutdown and restart. `TestProfileBetweenPasses` records overview and profile without starting a second scheduler. `TestCareDoesNotKeepAlive` verifies original cap and no login.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && sh scripts/check-imports.sh`

**Do not** use a ticker, schedule a login for a missed day, delay a foreground call behind a whole family or treat the daily interval as a TTL.

## E19-T10g. Accept evidence that a practice link may have changed

**Goal** — Allow only a verified observation from the matched plugin to flag the current route.

**Files:** `store/care.go`, `store/care_test.go`, `tara/care.go`, `tara/care_test.go`, `tara/client.go`, `tara/client_test.go`, `tara/execute.go`, `tara/execute_test.go`, `tara/types.go`, `tara/types_test.go`, `tara/platform.go`, `tara/platform_test.go`, `tara/taratest/client.go`, `tara/taratest/client_test.go`.

**Do**

1. Implement §6 ReportPractice and §9 ApplyPracticeEvidence. At operation start bind the verified subject's current assignment, route and check_seq to the matched target. Accept only a trusted practice crosswalk. A positive observation can bind reviewed local keys. Compare only corresponding identifier namespaces. Negative evidence must identify the previously linked practice.
2. Apply a hint in one checked transaction only if the route, check sequence, source and person still match. No mutation of GP, route, timestamps or rights. No login, recheck, extra GET or notification. Positive target answers alone never clear a hint. The next valid Health check clears it or records a verified change.

**Tests:** `TestPracticeHintOnly` changes just the hint flag. `TestWrongClinicNoHint` covers other clinics and unmeasured namespaces. `TestHintRaceHealthWins` rejects delayed evidence after a newer check. `TestHealthConfirmsOrClears` handles same GP and actual change. `TestUnknownProviderNoHint` rejects another target and stale subject.

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./tara/... && sh scripts/check-imports.sh`

**Do not** infer a GP from a local clinic selection, register.id, clinicId, gp.id, display name or lack of a row.

## E19-T10h. Project the matched patient's target permissions

**Goal** — Return only tools the caller could use for this particular person.

**Files:** `router/care.go`, `router/care_test.go`, `router/authz.go`, `router/authz_test.go`, `router/router.go`, `router/router_test.go`, `router/tools_meta.go`, `router/tools_meta_test.go`.

**Do**

1. Build the same validated platform index over router.Options.Services with the shared constructor. Keep it independent of the catalog implementation. For each distinct route resolve matching plugin, enabled and connected flags via status, then local patient identity and exact grant. Take a consistent cached actor snapshot with a principal recheck.
2. Filter actual declared tools through mayCall for that one target principal and actor. Return sorted names with read/write indication. No other patient, principal, contact, grant or target session data. Return an empty tool list for no matching scope, revoked access, an unsupported child or missing target enrollment. Expose granted tools separately from current connection readiness. Include distinct previous plugin matches for history.

**Tests:** `TestCareTargetPermissions` filters limited reads and named writes independently. `TestCareChildNeverUsesParentTools` returns empty for a self-only plugin. `TestCarePluginAvailability` covers disabled and disconnected with a valid grant. `TestCareMatchOrder` checks host precedence, practice fallback, no name matching and unknown. `TestCareTargetPrincipalRace` prevents cross-person disclosure.

**Accept:** `GOPROXY=off go test -race -count=1 ./router ./service && sh scripts/check-imports.sh`

**Do not** use anyGrantMayCall for a per-patient result, discover actors remotely, or import any services package.

## E19-T10i. Define the stored read contract

**Goal** — Give the care source one closed, independently grantable stored query.

**Files:** `service/service.go`, `service/service_test.go`, `service/manifest.go`, `service/manifest_test.go`, `services/health/tools_care.go`, `services/health/tools_care_test.go`, `tara/taratest/conformance.go`, `tara/taratest/conformance_test.go`.

**Do**

1. Add StoredRead and service.CareQuery per §7. Implement the health query factory and pure parser with closed input and bounded history. Leave it out of Tools until the authorized route lands.
2. Validate the exact source, name, effect and nonwrite constraints in Compile. Reject any other stored operation or competing CareSource. Add a dedicated stored case to CheckProvider against synthetic fixtures. Preserve HTTP status, scope and authorization checks for ordinary tools.

**Tests:** `TestCareQueryBounds` accepts empty args and rejects unsupported actor, freshness flags, invalid cursor or page size. `TestStoredToolConformance` rejects a second bypass and malformed query. `TestStoredReadNoHTTP` parses with nil operation and no requests.

**Accept:** `GOPROXY=off go test -race -count=1 ./service ./services/health ./tara/taratest && sh scripts/check-imports.sh`

**Do not** register the tool until the router has the stored read path.

## E19-T10j. Expose the stored care_team read

**Goal** — Serve one independently grantable stored read through the existing call route without a live session.

**Files:** `services/health/tools.go`, `services/health/tools_test.go`, `services/health/tools_basic_test.go`, `services/health/conformance_test.go`, `router/tools_call.go`, `router/tools_call_test.go`, `router/care.go`, `router/care_test.go`, `router/tools_meta_test.go`, `router/http_test.go`, `daemon/e2e_test.go`.

**Do**

1. Append the typed care_team descriptor to health.Tools with its conformance case. Preserve existing tool order. Exercise describe_service and restricted grants.
2. Route the stored query after normal source grant and tool checks, before Broker.Run. Apply §11 audit, actor scope, paging, reload and projection. Finish audit before delivery. Use cached evidence even when disconnected or very old. Empty history is unknown. A hint is advisory only. Add the target projection from T10h. No fourth MCP meta-tool.

**Tests:** `TestCareTeamNeverReadsRemote` uses fake clock after months, with connected and disconnected states, and counts zero Run, HTTP, switch and login calls. `TestCareTeamHistory` pages old routes with correct timestamps. `TestCareTeamGrantIsolation` checks profile-only, stale principal, child-only, revocation and write-only sibling scopes. `TestCareStoredDiscovery` checks independent read permission and no new meta-tool. `TestCareTeamAudit` hides body and identity columns.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && sh scripts/check-imports.sh`

**Do not** treat a hint or elapsed time as permission to refresh, grant through profile, use an arbitrary stored handler or automatically forward the request.

## E19-T10k. Show verified changes and prove routing end to end

**Goal** — Tell the owner which patient's GP changed and keep earlier conversations discoverable.

**Files:** `dashboard/services.go`, `dashboard/services_test.go`, `dashboard/auth_test.go`, `dashboard/templates/services.html`, `daemon/care_test.go`, `daemon/e2e_test.go`, `testutil/fakeportal/portal.go`, `testutil/fakeportal/portal_test.go`.

**Do**

1. On the authenticated services page show “Family doctor changed for <person>” with the most recent changed_at for that actor, from the stored latest actual GP transition. Escape names. Keep the notice available after restart. No notice for initial assignment, a practice move, a hint or a repeat check. No identity in flash, route or query.
2. Exercise two fake target plugins and the health fake with different adult and child practitioner fixtures. Drive connect, one daily pass, ordinary overview and profile, a stale hint, a platform move, a real GP change and a restart. Verify previous route discovery and unchanged tool permission checks. Tests use only local fakes and the injected clock.

**Tests:** `TestCareChangeNotice` shows only actual changes to the admin. `TestCareRouteEndToEnd` returns the new plugin plus the previous plugin with per-person grants. `TestThreeChildOverviewRoutes` uses three synthetic child observations, including two at branches of one practice. Verify exact host, missing host with verified registry claim, and a public name alone staying unmatched. `TestCareNoImplicitAction` proves no target calls, login or messages. `TestCarePrivacy` checks logs, audit, redirects and socket for personal and care markers.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && sh scripts/check-imports.sh`

**Do not** infer a change from failed Health I/O, publish a notification externally or add a new dashboard permission.

### Confirmed practitioner refusal and owner fallback

---

## E19-T10l. Record only a confirmed practitioner refusal

**Goal** — Keep the exception scoped to a verified owner and patient.

**Files:** `store/care.go`, `store/care_test.go`, `tara/care.go`, `tara/care_test.go`, `tara/client.go`, `tara/client_test.go`, `tara/types.go`, `tara/types_test.go`, `tara/taratest/client.go`, `tara/taratest/client_test.go`, `services/health/tools.go`, `services/health/tools_test.go`, `services/health/care.go`, `services/health/care_test.go`.

**Do**

1. Add §9 RecordPractitionerRefusal and clear refusal evidence on successful RecordCare. Preserve any open assignment and all dates. Use the same verified scope and generation as a successful read.
2. Implement §6 ReportPractitionerRefusal on the scoped care client and fake. Report only a denied practitioner part after HF1 op.Refusal confirms a live session. Apply the same rule to the single background GET, reusing the operation’s refusal decision. Skip errors before the request. Never classify the whole tool by its final error.

**Tests:** `TestOnlyPractitionerDenied` records a single confirmed refusal in each path with fake time. `TestSiblingDeniedStillReportsGP` keeps the practitioner and never opens fallback. `TestNoFallbackOnExpiry` excludes switch failure, dead session, failed check, ambiguous or malformed data and callback races. `TestRefusalKeepsOpenGP` preserves NULL valid_to, last_checked_at and previous routes.

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./tara/... ./services/health && sh scripts/check-imports.sh`

**Do not** add another probe, change HF1 projections, treat lack of a platform as a refusal or infer a general rule about children.

## E19-T10m. Read and revise an explicitly stated family doctor

**Goal** — Support a labelled owner statement only where authoritative evidence is unavailable.

**Files:** `store/care.go`, `store/care_test.go`, `store/owner_care.go`, `store/owner_care_test.go`, `router/care.go`, `router/care_test.go`, `router/tools_call.go`, `router/tools_call_test.go`.

**Do**

1. Implement §9 OwnerCare and SaveOwnerCare with current scope, confirmed refusal, no open Health assignment, injected time and revision checks. Append a statement or clear marker in the same transaction as the opaque admin audit. No derived registry numbers or new actors.
2. In the stored query use the current authorized owner and patient pair. Prefer Health. Otherwise show a qualifying owner entry with source and recorded_at or unknown per §11. Keep separate grant checks for source and target. Require a consistent snapshot so a concurrent Health result wins.

**Tests:** `TestOwnerCareGate` checks refusal, scope and stale revisions. `TestOwnerCareClearAndRestart` covers clear, restart and a later successful Health check with fake time. `TestCareUnknownBeforeStatement` covers no evidence and zero traffic. `TestHealthBeatsManual` checks source, dates, no fabricated GP change and no privilege expansion.

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./router && sh scripts/check-imports.sh`

**Do not** turn an owner statement into a verified assignment, infer a registration from a name or let it trigger an automatic action.

## E19-T10n. Offer the exception on the owner dashboard

**Goal** — Let the owner enter the missing GP once, then edit or clear that statement.

**Files:** `dashboard/dashboard.go`, `dashboard/dashboard_test.go`, `dashboard/services.go`, `dashboard/services_test.go`, `dashboard/care.go`, `dashboard/care_test.go`, `dashboard/auth_test.go`, `dashboard/templates/services.html`.

**Do**

1. Show the form only for eligible owner and patient pairs from T10m. Display the patient and source. Accept GP name, optional practice name and optional normalized platform host. Keep unknown fields empty.
2. Use one authenticated CSRF-protected POST to `/care` with opaque local person reference, revision and save or clear action. Recheck server-side eligibility. Reject forged, expired and oversized submissions. Use a fixed redirect, escape fields and keep values off URLs, flash, logs, socket and audit.

**Tests:** `TestOwnerCareDashboard` shows a form only for a proven practitioner denial. `TestOwnerCarePost` checks CSRF, forged actor, concurrent Health update, escape, edit and clear. `TestOwnerCarePrivacy` checks no care details in diagnostics or redirects.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard ./store && sh scripts/check-imports.sh`

**Do not** accept a personal code as a route parameter, request a provider login or ask about a child merely because profile failed.

### Compatibility with the later epics

The care tasks run before E16-T3. Keep its three/five meta-tool discovery unchanged. E20-T2b and T3 preserve the care slot and never extend expiry to fit it. E20-T6a continues to enforce ordinary named writes and the stored-read exception stays limited to this one pure read. E20-T9a must exercise care sources and stored queries separately from the cases requiring network requests. E21-T3c and E22-T7c validate the claims with the real generated catalog. The plugin amendments at the ends of their respective epic files specify the hint and evidence gates.

## Additions (senior, 2026-12-16): the QR accept chain joins in E19-T4

E18-T4 put the ported accept boundary in `providers/govsso/accept.go` (`acceptHome`: the accept POST, one fresh-CSRF retry with at most two posts, and the demand to land exactly on the starting portal). It is used by Mobile-ID only. The QR path still stops at E18-T3's `SessionInJar` boundary, which is safe because production keeps the old driver through E18.
- **E19-T4** wires `acceptHome` onto the completed QR exchange in `provider.Run`. `runQR` keeps the page CSRF token from `init` for it.
- Add `providers/govsso/qr.go` and `providers/govsso/bind.go` to E19-T4's files, next to the already listed `qr_test.go`.
- Update the QR request-sequence assertions (`TestQRFirstNull`, `TestSessionTokenRotation`, `TestQRConformance`) to include the accept and the landing.
- Add `TestQRLandsOnPortal`.


## Additions (senior, 2026-12-17): E19-T8b may hold pending suppression in the store

- Add `store/store.go` to E19-T8b's files, only for the in-memory set of actors whose grants are suppressed while a recovery reset is pending (guarded by the store mutex, cleared only after the reset transaction commits).


## Additions (senior, 2026-12-17): E19-T8e may update the daemon dashboard test

- Add `daemon/daemon_test.go` to E19-T8e's files, only to move `TestDaemonPassesProvidersToDashboard` to the selector-form values (`<service>|self`, `<service>|self|<tool>`) while keeping its purpose: the daemon hands the dashboard the same providers it compiles.


## Additions (senior, 2026-12-18): E19-T10i may update two daemon fixtures

- Add `daemon/e2e_test.go` and `daemon/identity_test.go` to E19-T10i's files, only to shadow the promoted `ReadCare` method on the injected second-portal fixtures (`secondPortal` and `identitySecondPortal`) so they do not accidentally satisfy `tara.CareSource` as competing wrappers around `health.Service`.


## Additions (senior, 2026-12-18): E19-T10j may update two fixtures

- Add `services/health/tools_care.go` to E19-T10j's files, only to reword `careTeamDescription` so it no longer contains the substring `person:` (the identity tests use that string as a secret marker; for example "care history of this person, the current …").
- Add `daemon/identity_test.go` to E19-T10j's files, only so the injected wrappers that are not a `tara.CareSource` (`identitySelfOnly`, and `secondPortal`/`identitySecondPortal` if they hit the same Compile rule) leave stored-read tools out of their `Tools()`. Do not weaken the `person:` marker scan.

# E22. Dokobit and perearst24 family doctor and nurse messages

**Executor: CODER** after E21, except T1, T4b and T9. Read `contracts.md` and the assigned row. Each CODER row is one branch and one commit under the plan README rules, including Red, Green, Refactor and all four repository checks in addition to **Accept**. Use only synthetic fixtures, the injected clock and local fakes. A listed test file may be created. No live traffic.

## Open questions

- **Can this tenant start classic Smart-ID or Mobile-ID using stored details without owner re-entry?** The handoff demonstrates a browser SDK collecting an ID and showing a comparison code. It establishes no supported server-side initiation or secure session-bound prefill. Require a supported one-shot start with phone approval and a trustworthy code surface. Never send saved details to a viewer or improvise a Dokobit endpoint. T4b gates this requirement. Manual widget support alone leaves decision 5 incomplete for this tenant.
- Which dedicated integration origin is approved for `origin_host`? For each method, can the SDK be restricted to that method, does it use callback or hosted return, and how is the result bound to the minted session? A working page elsewhere is insufficient. Verify exact cookie paths and flags, pre-auth rotation, login success and self-only patient membership evidence before registration.
- Which success and error responses identify a delivered write for each route? The handoff has request shapes only. T1 should use reviewed client contracts and synthetic fixtures. Unverified responses remain unknown. What does `open:false` mean? Preserve a refusal without a retry. Lifetime and extension effects remain unknown. No keepalive until separately measured.

## Decisions and wire contract (owner handoff, 2026-12-16)

- One disabled-by-default `perearst24` plugin, `health/providers`. Keep host a constructor parameter for fakes. Only `https://www.perearst24.ee` in production. JSON Accept and Content-Type, core-set Origin. Login/config under `/api`. Below **patient paths are relative to `/api/prm/patient`**. Never call staff clinic or misp paths. No other brands, represented people, `/api/persons`, eID Easy, passwords, websocket, questionnaires, uploads, downloads or signing.
- GET `/api/config` must show `prmFeatures.DOKOBIT_LOGIN_ENABLED` and exact `dokobitApiPath=https://id.dokobit.com`. POST `/api/dokobit-session` with **no body** returns `sessionToken` and pre-auth `CERTIFIC_SESSION_ID`. The isolated browser wrapper loads `https://id.dokobit.com/js/dokobit-integration.min.js` and calls `new DokobitIdentity({sessionToken,container,callback})`. On a valid one-time return token POST `/api/login/dokobit` with `{"dokobitReturnToken":token,"locale":"et"}` on the same jar. Revalidate session and promote only measured CERTIFIC_SESSION_ID and x-auth.
- Classic Smart-ID in the observed widget has a personal-code field, a push and a comparison code. No QR was observed. Widget Mobile-ID and ID card are separate evidence cells. A widget card can never reach E17. Only proven QR flows may present a scan instruction.
- Use `/api/config` again for identity. Explicit `loggedInUser:null` on 200 means expired. Missing or inconsistent proof is malformed. Bind principal to verified personalCode. The patient's ID is **loggedInUser.personId**, never loggedInUser.id or an entry from `/api/persons`. Use the private personId for membership and fallback. Never put personalCode or phoneNumber in patient URLs or results.

Every tool has a closed schema and uses service.DecodeArgs. IDs are explicit nonempty strings at MCP, converted losslessly to the verified wire type. Reject blank, malformed, duplicate or unknown input before any request. Preserve the supplied text, reject whitespace-only, invalid UTF-8 or over 8 KiB. No guessing a recipient or choosing the first conversation. Read pages return whole records, explicit completeness and continuation within the §7 limit. Reject oversize single items safely.

Each write is a separate `Write:true` tool and each mutation endpoint declares the exact `AgentWriteTool`. Recheck identity and target in the same exclusive operation. Keep the existing requested/verified actor audit and a fixed outcome only. No subject line, message body, attachments, arbitrary error text or response dump in audit, logs or errors. No automatic retry of any mutation. If delivery is unknown tell the caller to check the conversation before acting. A failed audit after dispatch cannot undo a send. Every write commit adds a positive and negative named-grant case, an exact request assertion and a body-marker leak check using `writecheck.Check` from §7 against the plugin-local fake. **Fake portal only. No live sends in CODER commits. The owner alone makes the first live send.**

## E22-T1. Establish the integration contract (SENIOR with owner)

**Goal** — Prove what this tenant allows per method.

**Files:** `services/health/providers/perearst24/README.md`, `services/health/providers/perearst24/testdata/{config,login,contacts,timeline,clinics,writes}.json`, `providers/dokobit/README.md`.

**Do**

1. Record registered origin, isolation policy, issuer and callback/redirect matrix, browser storage requirements, session binding, input ownership and supported control-code behavior. Confirm whether an agent can start a stored push with no new form.
2. Document synthetic evidence for the pre-auth cookie, config, patient scope, membership, pagination/order, ID wire types, action correlation and delivery response rules. Record expiry evidence and a conservative local budget. Mark unsupported cells unavailable.

**Tests:** Review wrong-origin, wrong-state, swapped token, anonymous, self and foreign patient fixtures plus redacted wire examples for the four mutation paths.

**Accept:** SENIOR lists per-method pass, blocked or unknown. Synthetic work may continue, production registration requires one proven method.

**Do not** ask a coder to run the real SDK, send a message or retain a real login token.

---

## E22-T2a. Claim one interactive viewer

**Goal** — Keep private launch data and result submission off ordinary status paths.

**Files:** `internal/liveqr/manager.go`, `internal/liveqr/manager_test.go`, `internal/liveqr/controller.go`, `internal/liveqr/controller_test.go`, `dashboard/live.go`, `dashboard/live_test.go`, `dashboard/dashboard.go`, `dashboard/dashboard_test.go`, `dashboard/middleware.go`, `dashboard/middleware_test.go`.

**Do**

1. Extend §11 with exact POST claim and result routes. Require exact configured Origin, scoped viewer credential, per-view CSRF, live authorization, deadline, controller match and one-time challenge. Reserve one controller under lock. Recheck broker outside lock. Strict bounded input and single completion.
2. Keep manual push-capable chooser restricted to an owner-created, admin-authorized attempt. Agent viewers may control only a proved scan-only or approved one-shot bound method. No owner gate on a supported stored agent push. Lost controller requires a fresh attempt.

**Tests:** `TestForeignOrigin` rejects absent, repeated or wrong Origin. `TestDuplicateResult` accepts once. `TestExpiredController` blocks replacement and revocation. `TestAgentCannotLaunchArbitraryPush` blocks an unrestricted chooser.

**Accept:** `GOPROXY=off go test -race -count=1 ./internal/liveqr ./dashboard && sh scripts/check-imports.sh`

**Do not** change global dashboard auth or expose launch values via GET.

## E22-T2b. Isolate widget rendering

**Goal** — Load the provider integration outside the broker origin.

**Files:** `dashboard/live.go`, `dashboard/live_test.go`, `dashboard/middleware.go`, `dashboard/middleware_test.go`, `dashboard/static/live.js`, `dashboard/templates/login_live.html`, `dashboard/live_browser_test.html`.

**Do**

1. Permit only the selected preapproved HTTPS frame in viewer CSP. Keep local scripts, frame-ancestors none, no-referrer and no-store. Use a separate approved site with no shared cookies. Apply minimal sandbox. No third-party JS in dashboard or viewer.
2. Check event.origin, event.source, challenge, exact schema and phase in both directions. Send launch after verified ready only. Post the opaque result once to the authenticated same-origin handler. Other viewers see waiting only. Drop frame and clear transient state on expiry.

**Tests:** `TestNoAdminCookieForwarded` checks no credential or proof in HTML or URL. `TestWidgetCSP` checks viewer-only frame origin and unchanged admin policy. `TestBrowserHarness` checks local synthetic harness assets for hostile frame, replay and expired view cases, exercised by SENIOR in T9.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard && sh scripts/check-imports.sh`

**Do not** use wildcard postMessage, serve SDK code from dashboard, relay arbitrary URL instructions or scrape pixels.

## E22-T3. Hand off to the owner’s browser

**Goal** — Use one shared live page from dashboard, CLI and agent surfaces.

**Files:** `daemon/control.go`, `daemon/control_test.go`, `cmd/tara-brokerd/login.go`, `cmd/tara-brokerd/login_test.go`, `dashboard/login_flow.go`, `dashboard/login_flow_test.go`, `router/login.go`, `router/login_test.go`, `docs/control-socket.md`.

**Do**

1. Mint one scoped owner URL per browser-required consumer and attempt. Emit browser_required and browser_url to that owner socket only, preserve JSON stream, open via explicit user action on the owner machine. A manual push-capable widget requires the admin check on the browser side.
2. Agent login returns its own ticket only for supported offers. Distinguish widget comparison from broker code. Omit fake QR text. Keep raw sessionToken, callback token, state and contacts out of stream and MCP.

**Tests:** `TestCLIWidgetHandoff` checks one URL despite repeated snapshots. `TestNoLaunchTokenOnSocket` searches JSON for synthetic secrets. `TestAgentChooserNeedsOwner` denies unsafe manual chooser. `TestWidgetHasNoTextQR` tests agent response.

**Accept:** `GOPROXY=off go test -race -count=1 ./cmd/tara-brokerd ./daemon ./dashboard ./router && sh scripts/check-imports.sh`

**Do not** launch a browser on the daemon host or send a widget initialization secret to the CLI.

## E22-T4a. Implement the embedded Dokobit provider

**Goal** — Make the browser callback reusable across portals.

**Files:** `providers/dokobit/bind.go`, `providers/dokobit/bind_test.go`, `providers/dokobit/embedded.go`, `providers/dokobit/embedded_test.go`, `providers/dokobit/widget/index.html`, `providers/dokobit/widget/bridge.js`, `providers/dokobit/widget/bridge_test.html`, `authn/authntest/runtime.go`, `authn/authntest/runtime_test.go`.

**Do**

1. Implement dokobit.Embedded from §6. PortalIO handles declared mint and finish. Run uses only Runtime.Browser. Require sessionToken, one launch and one returnToken. Enforce T1-supported method and controller restrictions. Make unverified choices absent.
2. Build separately deployed wrapper with SDK initialization described above. Validate exact parent and schema, challenge, callback binding and teardown. No portal cookies. Add a fake SDK to the test page only. Manual classic displays the widget's comparison code. E17 proof is never requested.

**Tests:** `TestClassicPersonalCodeOnly` models provider-owned input without phone. `TestWidgetOwnsCode` leaves broker comparison empty. `TestReturnTokenOnce` rejects replay or wrong challenge. `TestWrongFrameSource` covers synthetic bridge rejection. `TestTwoPortalMints` separates bindings.

**Accept:** `GOPROXY=off go test -race -count=1 ./providers/dokobit ./authn/... && sh scripts/check-imports.sh`

**Do not** call id.dokobit.com from Go, evaluate remote scripts in daemon, guess QR support or enable stored pushes here.

## E22-T4b. Resolve stored push support for this tenant (SENIOR with owner)

**Goal** — Keep the owner’s agent-start requirement explicit without inventing a protocol.

**Files:** `providers/dokobit/README.md`, `docs/plan/contracts.md`, `docs/plan/E22-dokobit-perearst24.md`.

**Do**

1. Determine whether this tenant supports secure session-bound initiation and trustworthy code delivery without exposing the saved fields. Require agent start itself to initiate a single push without manual re-entry. Prove per-method restriction and no later recipient substitution.
2. If proven, specify the exact approved transport and add a separate bounded CODER binding task before activating this offer. Reuse E19 Inputs, E16 rate and pin and shared comparison surfaces. Until then retain owner-only manual widget and mark agent push unsupported for Dokobit. Other eligible providers continue to support agent pushes.

**Tests:** Require a synthetic stored-identity initiation test with one push on join, refusal on changed owner, visible comparison and zero disclosure on browser, MCP and socket.

**Accept:** Publish the support matrix and exact follow-up contract or an explicit blocked status.

**Do not** turn an unverified prefill, a chooser or a manual browser step into a claimed autonomous push.

## E22-T5. Support a verified hosted return conditionally

**Goal** — Reject redirects whose only return destination is the portal SPA.

**Files:** `providers/dokobit/redirect.go`, `providers/dokobit/redirect_test.go`, `providers/dokobit/README.md`.

**Do**

1. Test the observed candidate POST `/api/dokobit-session/redirect` with fresh state and a provider URL. Only if T1 proves a broker-compatible supported return, implement that exact handoff. Require exact destination, one-use state, method and pre-auth jar.
2. A return to `/login/dokobit/redirect?session_token&state` on the portal alone is unsupported. In that case implement negative capability validation and document why the offer stays absent.

**Tests:** `TestWrongState` refuses replay and state mismatch. `TestPortalOnlyReturnUnavailable` suppresses offer. `TestSmartIDPlusRedirect` requires a documented bridge and never invents a QR.

**Accept:** `GOPROXY=off go test -race -count=1 ./providers/dokobit && sh scripts/check-imports.sh`

**Do not** intercept a portal callback or put return tokens in broker URLs.

## E22-T6. Model Certific and the fake browser

**Goal** — Build a local patient backend independent of the SDK.

**Files:** `services/health/providers/perearst24/fake_test.go`, `services/health/providers/perearst24/login_test.go`.

**Do**

1. Implement synthetic config, empty-body mint, pre-auth cookie binding, once-only finish, rotated cookies, anonymous 200 and owner/other-patient states. Model controller success with a fake opaque token.
2. Add patient list, timeline, clinics, types and write recording with selectable outcomes. Deny every unexpected path and origin.

**Tests:** `TestPreauthCookieRequired` rejects a new jar. `TestSwappedReturnRejected` covers different mint and replay. `TestFakePatientOnly` rejects staff and other brands.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/perearst24 && sh scripts/check-imports.sh`

**Do not** run remote JS or add fake patient routes to the shared broker.

## E22-T7a. Establish the portal session

**Goal** — Turn a verified Dokobit completion into a scoped Certific session.

**Files:** `services/health/providers/perearst24/portal.pending`, `services/health/providers/perearst24/login.go`, `services/health/providers/perearst24/login_test.go`, `services/health/providers/perearst24/service.go`, `services/health/providers/perearst24/service_test.go`, `services/health/providers/perearst24/endpoints.go`, `services/health/providers/perearst24/endpoints_test.go`.

**Do**

1. Add marker, a package-private constructor and binding per T1. Validate config again in Prepare. Only measured issuer, method and frame may proceed. Finalize uses the original jar and exact locale/body. Use explicit anonymous versus missing semantics for CompleteLogin, Liveness and VerifySelf.
2. Use Passive with T1 conservative estimate. Omit POST /api/login/extend pending evidence. Keep userId and personId distinct. Refuse mismatched owner and incomplete patient proof.

**Tests:** `TestDifferentBrandNoCookies` rejects impostor issuer and other host. `TestDisabledMethodsHidden` prevents mint on a disabled feature. `TestConfigIdentity` tests null, missing, changed and self. `TestSameJarFinalize` verifies empty mint body and exact finish.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/perearst24 && sh scripts/check-imports.sh`

**Do not** promote pre-auth cookies as proof of login.

## E22-T7b. List patient conversations

**Goal** — Return newest-first e-contacts and establish scoped membership.

**Files:** `services/health/providers/perearst24/tools.go`, `services/health/providers/perearst24/tools_test.go`, `services/health/providers/perearst24/contacts.go`, `services/health/providers/perearst24/contacts_test.go`, `services/health/providers/perearst24/endpoints.go`, `services/health/providers/perearst24/endpoints_test.go`, `services/health/providers/perearst24/service.go`, `services/health/providers/perearst24/service_test.go`.

**Do**

1. Implement `conversations({page?,size?})` via GET `/e-contacts?size=&page=` using measured paging base and ordering. Decode eContacts. Return id, clinicId/name, status, type, flow, createdAt, waitingFor and waits_for_patient. Keep actions privately for latest correlation. Return explicit continuation on possibly full pages.
2. Provide bounded lookup of a specific ID in the verified self-only membership set per T1. Reject missing, ambiguous or incomplete evidence. Never match patient by display name.

**Tests:** `TestNewestFirst` checks sorting, bounds and PATIENT versus null. `TestPatientMismatch` refuses unproved membership. `TestNoGenericResource` rejects arbitrary paths and extra keys. `TestContactPageLimit` retains whole records.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/perearst24 && sh scripts/check-imports.sh`

**Do not** treat a guessed ID as authority or return entire action arrays.

## E22-T7c. Register a working portal

**Goal** — Enable only methods with real integration evidence.

**Files:** `services/health/providers/perearst24/portal.go`, `services/health/providers/perearst24/portal_test.go`, `services/health/providers/perearst24/conformance_test.go`, `services/health/providers/perearst24/integration_test.go`, `services/health/providers/perearst24/portal.pending`, `catalog/providers_gen.go`.

**Do**

1. Require T1 approved isolated integration, the offline T2b browser checks, then T9 evidence before release and a verified local session budget. Add Plugin and manifest. Remove marker and generate. Pass the configured origin gate through approved binding metadata.
2. Drive real core and simulated browser on the fake transport. If a method is still blocked, omit it and record reason. With no verified method leave pending and defer registration. Run later fixture work only against the package-local constructor from T7a, with no generated entry. Rerun this gate before release.

**Tests:** `TestConformance` covers list and refusal. `TestPortalLifecycle` checks pre-auth exchange, cookies, recovery, identity and disable. `TestNoUnapprovedOffer` hides unsupported tenant.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && GOPROXY=off go run ./internal/portalgen generate -check && sh scripts/check-imports.sh`

**Do not** ship a default-enabled plugin or hardcode this portal in core.

## E22-T7d. Read the timeline

**Goal** — Expose ordered patient and clinic messages with safe attachment metadata.

**Files:** `services/health/providers/perearst24/timeline.go`, `services/health/providers/perearst24/timeline_test.go`, `services/health/providers/perearst24/tools.go`, `services/health/providers/perearst24/tools_test.go`, `services/health/providers/perearst24/endpoints.go`, `services/health/providers/perearst24/endpoints_test.go`, `services/health/providers/perearst24/conformance_test.go`, `services/health/providers/perearst24/fake_test.go`.

**Do**

1. Implement `conversation({conversation_id,limit?,offset?})`. Verify list membership before GET `/e-contacts/{id}/timeline`. Validate eContact against membership. Keep timelinePoints order. Map type PATIENT or CLINIC, text, actorName or creator, createdAt, files id/name/mimeType/pending/scanResult. Strip URLs.
2. Correlate latestAction.id to the same contact’s actions. Expose actionable ID only on a verified match. Preserve waitingFor, status, type and clinic. Refuse stale or inconsistent state on writes.

**Tests:** `TestTimelineOrder` checks sender and whole-message pages. `TestFileURLAbsent` never projects or follows a URL. `TestActionBelongsToContact` refuses cross-thread action. `TestForeignContactNoTimeline` checks no request.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/perearst24 && sh scripts/check-imports.sh`

**Do not** infer action from array position or expose file retrieval.

## E22-T7e. Find member clinics and types

**Goal** — Give the caller explicit clinic and type choices for a new conversation.

**Files:** `services/health/providers/perearst24/clinics.go`, `services/health/providers/perearst24/clinics_test.go`, `services/health/providers/perearst24/tools.go`, `services/health/providers/perearst24/tools_test.go`, `services/health/providers/perearst24/endpoints.go`, `services/health/providers/perearst24/endpoints_test.go`, `services/health/providers/perearst24/conformance_test.go`, `services/health/providers/perearst24/fake_test.go`.

**Do**

1. Implement `clinics({})` after fresh self check. GET `/clinics?personId=<loggedInUser.personId>&locale=et` plus `/e-contact-types?locale=et`. Return only member:true clinics with ID, name and open. Join each clinic’s allowed eContactTypes to eContactTypesImproved by id for labels.
2. Share a resolver for one explicit member clinic and its own permitted type. Require unambiguous membership, never default to first member. Preserve false as observed without inferring policy.

**Tests:** `TestClinicsUsePersonID` uses a fixture with distinct id and personId. `TestClinicTypesAreLocal` excludes other clinic’s types. `TestClosedFlag` preserves false. `TestMultipleMembers` requires explicit ID.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/perearst24 && sh scripts/check-imports.sh`

**Do not** query /api/persons or include unrelated profile data.

## E22-T8a. Send or reopen

**Goal** — Select exactly one route from a freshly verified conversation.

**Files:** `services/health/providers/perearst24/send.go`, `services/health/providers/perearst24/send_test.go`, `services/health/providers/perearst24/tools.go`, `services/health/providers/perearst24/tools_test.go`, `services/health/providers/perearst24/endpoints.go`, `services/health/providers/perearst24/endpoints_test.go`, `services/health/providers/perearst24/conformance_test.go`, `services/health/providers/perearst24/integration_test.go`, `services/health/providers/perearst24/fake_test.go`, `services/health/providers/perearst24/README.md`.

**Do**

1. Add `send_message({conversation_id,text})`. Read current membership and timeline. For confirmed open SUBMITTED use POST `/e-contacts/{id}/info`. For COMPLETED use POST `/e-contacts/{id}/reopen`. When an inquiry awaits the patient direct to answer_question. Refuse unknown or conflicting states before send.
2. Both endpoints accept exactly `{infoText:text,infoFileIds:[]}`. Apply T1 receipt mapping and return the chosen operation and conversation ID. A refusal or lost reply never triggers the alternate endpoint.

**Tests:** `TestSendOpen` posts info once. `TestSendCompleted` posts reopen once. `TestNoFallbackAfterError` covers timeout, rejection and unknown status. `TestSendGrantAudit` verifies masked body and exact named write.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/perearst24 && sh scripts/check-imports.sh`

**Do not** close the contact, upload files or automatically retry.

## E22-T8b. Answer a clinic inquiry

**Goal** — Complete only the current question the caller identified.

**Files:** `services/health/providers/perearst24/answer.go`, `services/health/providers/perearst24/answer_test.go`, `services/health/providers/perearst24/tools.go`, `services/health/providers/perearst24/tools_test.go`, `services/health/providers/perearst24/endpoints.go`, `services/health/providers/perearst24/endpoints_test.go`, `services/health/providers/perearst24/conformance_test.go`, `services/health/providers/perearst24/integration_test.go`, `services/health/providers/perearst24/fake_test.go`, `services/health/providers/perearst24/README.md`.

**Do**

1. Implement `answer_question({conversation_id,action_id,text})`. Require verified member contact, waitingFor PATIENT, matching timeline.latestAction.id and matching clinic INQUIRY action on that contact. Refetch immediately before mutation.
2. POST `/actions/{actionId}/inquiry/complete` once with `{answer:text,answerFileIds:[]}`. Apply T1 mapping. Return only safe outcome and IDs.

**Tests:** `TestAnswerLatest` checks exact body and action path. `TestStaleActionNoSend` covers newer action, different contact, INFO, patient author and no waiting. `TestAnswerGrantAudit` checks sibling grant denial and no body. `TestUnknownAnswerNoRetry` simulates lost acknowledgment.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/perearst24 && sh scripts/check-imports.sh`

**Do not** infer the intended question from a message or fall back to info.

## E22-T8c. Start a new conversation

**Goal** — Submit the simple patient fallback for one explicit clinic and type.

**Files:** `services/health/providers/perearst24/new_conversation.go`, `services/health/providers/perearst24/new_conversation_test.go`, `services/health/providers/perearst24/tools.go`, `services/health/providers/perearst24/tools_test.go`, `services/health/providers/perearst24/endpoints.go`, `services/health/providers/perearst24/endpoints_test.go`, `services/health/providers/perearst24/conformance_test.go`, `services/health/providers/perearst24/integration_test.go`, `services/health/providers/perearst24/fake_test.go`, `services/health/providers/perearst24/README.md`.

**Do**

1. Implement `new_conversation({clinic_id,e_contact_type,text})`. Recheck loggedInUser.personId, matching verified principal, member:true clinic and allowed type immediately before mutation. Reject patient overrides.
2. POST `/e-contacts/fallback` once with `{eContactType,patientPersonId,clinicId,text,fileIds:[],aiQuestionnaireId:null,sickLeaveType:null}`. Keep both nulls. Report open:false refusal as a fixed safe portal refusal, no retry. Return a new ID only when proved by response.

**Tests:** `TestFallbackExact` uses personId and exact nulls. `TestNonmemberOrTypeDenied` issues no POST. `TestClosedClinicRefusal` preserves rejection without retry or AI flow. `TestFallbackGrantAudit` checks exact grant and marker absence.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/perearst24 && sh scripts/check-imports.sh`

**Do not** default a clinic, use a staff endpoint or invoke the AI flow.

## E22-T9. Rehearse the approved browser boundary (SENIOR with owner)

**Goal** — Verify integration, patient scope and release gates.

**Files:** `providers/dokobit/README.md`, `services/health/providers/perearst24/README.md`.

**Do**

1. Exercise the synthetic bridge pages offline in target browsers, including cross-site entry, CSP, Strict cookies, wrong source, replay and no secret in history. With owner approval verify the registered handoff, comparison and recovery for each intended real login method.
2. Review observed acknowledgments only after the owner independently chooses to send a genuine message. Record route-specific confidence without any content.

**Tests:** Check browser isolation, CLI-to-browser handoff, no contact leakage, refusal and restart. Reconcile T1 assumptions with actual owner observations.

**Accept:** Record supported and blocked methods and writes independently before release. Leave blocked capabilities hidden.

**Do not** send any test message or enable other brands.

## Additions (owner, 2026-12-16): headless classic Smart-ID through Dokobit is verified

Answers the first open question above. Measured live with the owner (three pushes; the third completed end to end). This supersedes the "browser widget only / never call id.dokobit.com" parts of the design for this tenant: the daemon drives the same plain HTTP the widget uses, with the stored personal code (decision 5), no browser, no owner re-entry.

1. Mint: `POST https://www.perearst24.ee/api/dokobit-session` (empty JSON) → `{sessionToken}`; pre-auth `CERTIFIC_SESSION_ID` in the attempt's jar.
2. Form config: `GET https://id.dokobit.com/auth/{sessionToken}?locale=et&version=2` with `X-Requested-With: XMLHttpRequest` → HTML whose `<div id="dokobit-identity-config">` carries `data-*` attributes (HTML-escaped JSON): `data-supported-methods` (here mobile, smartid, smartcard), `data-smart-id-form` `{fields{codeSmartid, countrySmartid(value "ee")}, method:"POST", action:"/api/authentication/{token}/smartid"}`, `data-smart-id-status-url` `/api/authentication/{token}/smartid/status`, `data-mobile-form` `{fields{phoneMobileid, codeMobileid, phonePrefixMobileid(choice "ee")}, action:"/api/authentication/{token}/mobile"}`, `data-mobile-status-url`, `data-smart-id-qr` empty (Smart-ID QR is OFF for this tenant: classic only), web-eid and smartcard URLs, `data-status-complete-url`. Take action/status URLs from this config; do not hardcode them.
3. Start: `POST https://id.dokobit.com{action}` form-urlencoded `codeSmartid=<isikukood>&countrySmartid=ee`, `X-Requested-With: XMLHttpRequest` → `{status:"ok", control_code:"NNNN"}` (four digits, leading zero possible, e.g. "0439"). Publish the control code to the owner's surfaces for comparison.
4. Status: `GET https://id.dokobit.com{status-url}` every 3 s (widget default 3000 ms; Smart-ID timeout ~90 s) → `{status:"waiting"}` … then `{status:"ok", secretToken}` on approval; `{status:"error", message}` on refusal/timeout. POST to the status URL is 405.
5. Finalize: `POST https://www.perearst24.ee/api/login/dokobit` `{"dokobitReturnToken": <secretToken>, "locale":"et"}` on the same jar → 200; then `GET /api/config` → `loggedInUser` non-null and `loggedInUser.personalCode` equals the code used (self proof). Sending the sessionToken instead of the secretToken gives 500.
6. Mobile-ID is the same pattern with the mobile form (not exercised).

Consequences: `providers/dokobit` gets a headless classic/MID binding (no widget page) as the primary path; the browser widget/live page remains only for the owner's interactive use if ever needed. Tests use a fake Dokobit host with these shapes; no live pushes in CODER commits. Secret token, session token and personal code never in logs/audit/URLs.

---

## Additions (owner, 2026-12-16) — family-practice platform

These changes override the matching rows. Use E19 Additions and contracts §§4, 6, 9 and 11. The plugin stays self-only.

- **T1, SENIOR evidence (2026-12-16).** The owner observed Certific OÜ and `www.perearst24.ee` in Health, with no projected platform code. The public `GET /api/prm/public/clinic` lists “Oma Tervis Perearstikeskus” as a possible alias of Oma tervis OÜ. A similar name proves neither registration nor membership. Use only as advisory evidence. Record independently verified, unambiguous organizationRegCode mappings in the plugin README before claiming them. Leave PracticeRegCodes and Codes empty until independently measured. No patient links, invented identifiers, live directory fetches or copied production responses in CODER fixtures.
- **Source boundary.** HF1 overview and profile practitioner data, plus Health connect and daily reads, are primary for SELF and children. A denied sibling part cannot enable fallback. E19 supports an owner statement after a verified practitioner refusal. A future represented-person path must prove the relationship via `GET /api/persons` and verify the child before using `GET /api/prm/patient/clinics?personId=<child>`. Never reuse loggedInUser.personId for a child or infer a GP from membership. No new child calls in this epic.
- **T7c** adds `Manifest.Policy.Platforms.Hosts` for `www.perearst24.ee` and `perearst24.ee` in the existing `portal.go`. Use the existing `conformance_test.go` for `TestPlatformClaims`. Check exact normalized matches, no sibling brand or suffix matches, empty unmeasured Codes and PracticeRegCodes, and catalog collision rejection. Check that the host wins over another practice claim, and only a verified exact practice number can provide a secondary match when no host matches. Claims do not add HTTP origins. The bare alias is for matching only. All portal requests still use www.perearst24.ee.
- Insert the next row after T7e. Only a later authorized Health check can resolve a hint. The tool never requests that check.

---

## E22-T7f. Report a possible practice change

**Goal** — Flag a verified mismatch on the matched patient’s current route.

**Files:** `services/health/providers/perearst24/clinics.go`, `services/health/providers/perearst24/clinics_test.go`, `services/health/providers/perearst24/integration_test.go`, `services/health/providers/perearst24/fake_test.go`, `services/health/providers/perearst24/README.md`.

**Do**

1. Use the already fetched self-scoped patient clinics response before filtering the member list. Through tara.ReportPractice identify the linked practice by verified crosswalk or prior proven local clinic association. An explicit member:false for that clinic is a hint.
2. Ignore other nonmembers, missing rows, open:false, unrelated brands and uncertain evidence. Never compare clinicId directly to a national registry code. Keep unmeasured crosswalks disabled. Exercise the positive mapping using synthetic evidence.

**Tests:** `TestLostMembershipHint` marks only the verified linked clinic. `TestOtherNonmemberIgnored` covers unrelated, missing and closed clinics. `TestClinicHintNoReroute` leaves the old GP, route, dates and rights intact. `TestPublicAliasAdvisoryOnly` uses synthetic clinic and practice aliases in the local fake. Without a verified host or practice number the result stays unmatched. A public name alone cannot produce a hint, identify a patient or grant access.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/perearst24 && sh scripts/check-imports.sh`

**Do not** add a request, switch platform, mark a GP change, disable a grant, start login or send a message.

- Session lifetime (measured 2026-12-16): about 10 h from login even with a read every minute (12:25 → 401 at 22:24). Set the perearst24 policy Renew MaxAge to 10h with a margin, so the daemon re-logs in before the cap.

## Additions (senior, 2026-12-18): E22-T1 frozen; decisions that unblock E22-T6

The contract is `services/health/providers/perearst24/README.md` and `providers/dokobit/README.md`, with fixtures in `services/health/providers/perearst24/testdata/`. Only headless classic Smart-ID is proven; the README's open items gate the rows they name.
- E22-T6's fake accepts a mint with no body or with `{}` (the plan says both; the binding row decides what the client sends). It rotates `CERTIFIC_SESSION_ID` at finish, the stricter case, so the client must take the cookie from the finish answer.
- E22-T6's fake models write outcomes from `writes.json` `fake_outcomes` only; real delivery responses stay open until E22-T9.

## Additions (senior, 2026-12-20): E22-T4a status-only finish

- Dokobit's successful finish is an empty HTTP 200, so `PortalIO.JSON` gains a status-only form: nil output means send, require 2xx, read and discard the body within the small JSON limit, decode nothing (contracts §6 amended in this commit). Transport and status errors stay as today.
- Add `tara/login_runtime.go`, `tara/login_runtime_test.go` and `authn/authn.go` (doc comment only) to E22-T4a's files for that change, with an empty-200 regression test in `tara/login_runtime_test.go` and the finish test in `providers/dokobit`.

## E22-T4c. Implement the headless classic Dokobit binding

Senior row added 2026-12-20. The owner's 2026-12-16 addendum makes headless classic Smart-ID the primary perearst24 login, and E19's E22-T7a addition requires it, but no row built it (the E22-T7a review stopped on that). Run it before E22-T7a.

**Goal** — Log in with classic Smart-ID through Dokobit's plain HTTP, with no browser or widget.

**Files:** `providers/dokobit/headless.go`, `providers/dokobit/headless_test.go`, `providers/dokobit/bind.go`, `providers/dokobit/bind_test.go`, `providers/dokobit/README.md`, `authn/authn.go`, `authn/authn_test.go`, `tara/login_runtime.go`, `tara/login_runtime_test.go`, `docs/plan/contracts.md` (only if the landed signature needs a correction).

**Do**

1. Add `Headless(key string, cfg Portal) authn.Binding` (contracts §6, binding key `dokobit-headless`). Offer only classic Smart-ID: `InputPersonalCode`, `SurfaceCompare`, `StoredPush`, like the `native` classic offer in `providers/direct`. Mobile-ID stays unoffered (not exercised live).
2. Follow addendum steps 1–5 exactly on one attempt jar: mint through `PortalIO.JSON`; fetch the form config from `https://id.dokobit.com/auth/{sessionToken}?locale=et&version=2` with `X-Requested-With: XMLHttpRequest` and parse only `#dokobit-identity-config` `data-*` (HTML-escaped JSON) within the HTML limit; require `smartid` in supported methods and the exact form action and status URL shapes under `/api/authentication/{token}/`; POST the form-urlencoded start with the stored personal code and `countrySmartid=ee`; publish the four-digit control code (leading zero kept) on the compare surface; poll the status URL by GET every 3 s on the injected clock until `ok` with `secretToken`, `error`, or the attempt deadline; finalize with `{"dokobitReturnToken":secretToken,"locale":<cfg.Locale>}` through `PortalIO.JSON`.
3. Exact origin `https://id.dokobit.com` for every Dokobit request; no redirects followed; one start per attempt and no retry of the start; refuse a missing or malformed control code, a token that is not opaque, or an unknown status. Session token, secret token and personal code never in logs, audit, errors or URLs other than the token path Dokobit itself defines.

**Tests:** `TestHeadlessClassicLogin` runs mint → config → start → waiting, waiting, ok → finish against a synthetic fake Dokobit host and fake portal. `TestHeadlessControlCodeLeadingZero` publishes `"0439"`. `TestHeadlessRefusal` maps `error` and timeout to fixed codes without a finish request. `TestHeadlessConfigShape` rejects a missing config div, no smartid method and a foreign action path. `TestHeadlessOneStart` sends exactly one start. `TestHeadlessNoSecretsLogged` checks logs, errors and audit.

**Accept:** `GOPROXY=off go test -race -count=1 ./providers/dokobit ./tara/... && sh scripts/check-imports.sh`

**Do not** load the widget script, use a browser, offer Mobile-ID or card, or send a live push.

## Additions (senior, 2026-12-20): E22-T7a uses the headless binding

- E22-T7a binds perearst24 to `dokobit.Headless` (from E22-T4c) as its login; the embedded widget binding stays unavailable until its evidence (E22-T9). Add `providers/dokobit` to nothing in T7a: it only calls the constructor.

## Additions (senior, 2026-12-20): E22-T4c templated provider routes

Answers the E22-T4c question (option 1). The Dokobit paths carry the session token minted in Prepare, so a keyed provider route may be a template:
- `authn.Route.Path` may contain `{name}` segments, as portal `tara.Endpoint` paths already do. `authn.Request` gains `PathArgs map[string]string` and `Query url.Values` (contracts §6 amended). The runtime substitutes each value into exactly one whole segment and refuses an empty value, a missing or extra name, and any value with `/`, `\`, `%`, `?`, `#`, `..` or characters outside `[A-Za-z0-9._~-]`, max 256 bytes. The method still comes only from the declared route; exact origin; no redirects unless the rule already allows them. Existing exact-path routes behave as today.
- Dokobit declares `GET /auth/{token}` (query `locale`, `version`), `POST /api/authentication/{token}/smartid` (form body) and `GET /api/authentication/{token}/smartid/status` on `https://id.dokobit.com`. The provider checks that the config's action and status URL equal those paths for the same token before using them.
- Tests in `tara/login_runtime_test.go`: substitution, every refused value, method from the route, unkeyed request unchanged.

## Additions (senior, 2026-12-20): E22-T7b runs on the T1 fixture assumptions

T1 open items 5–7 (paging base and order, represented-patient scope, ID wire types) cannot be measured in a CODER row. E22 coder rows use the frozen synthetic fixtures: page base 0, default size 20, maximum 100; scan every page, then sort locally by `createdAt`, newest first; only the self-only membership rule; IDs as positive JSON integers with no coercion. Anything else fails closed with a fixed malformed error. The owner measures items 5–7 in E22-T9 before the first live write; a mismatch becomes a plan correction there. No QUESTIONS.md entry is needed for them.

## Additions (senior, 2026-12-20): E22-T7f scope

E22-T7f may change `store/care.go` and `store/care_test.go`. The change is limited to `ApplyPracticeEvidence`: a first-read `former` observation with a verified same-namespace registration may establish the exact local link and the stale hint when the route has no link yet. It must never rebind an already linked route.

# E21. e-Perearstikeskus family doctor and nurse messages

**Executor: CODER** after E20 and the E17 provider split. T1 and T9 are SENIOR with owner. Read `contracts.md` and the assigned row. Each CODER row is one branch and one commit under the plan README rules, including Red, Green, Refactor and all four repository checks in addition to **Accept**. Use only synthetic fixtures, the injected clock and local fakes. A listed test file may be created. No live traffic.

## Open questions

- T1 must supply exact QR refresh/status bodies, session ID handling, terminal/failure shapes and the self-only representerPerson mapping. Which fields prove the authenticated person and patient coincide? Cookie flags and paths were measured on 2026-12-29 (see the README Transport section and the decision above).
- The owner’s two lists were empty. Before enabling reply, what proves the complete, current thread and its latest message, including tied times, closed states and special workflows? A fetch by Message.id alone proves only that row. Confirm attachment filename field before projecting names. Check whether a different platform contains the chats. No platform switching in this epic.
- Mobile-ID response/code fields and native card challenge/submit remain unverified. Only T7/T8 wait for those. Unknown server lifetime does not authorize keepalive.

## Decisions and wire contract (owner handoff, 2026-12-16)

One plugin `eperearstikeskus`, category `health/providers`, default disabled. Production origin `https://eperearstikeskus.ee`. Prefix **every** REST path below with `/egp_core`. Send JSON Accept and Content-Type and core-derived Origin. No CSRF requirement observed. Measured 2026-12-29: required `JSESSIONID` at `/egp_core` (`HttpOnly`, no `Secure`) and optional `AWSALB` at `/` (seven days, no `Secure`, needed for the balancer), both stored as `Secure` (`UpgradeSecure`); `AWSALBCORS` is not needed or declared. Wrong path or host is refused. No TARA, wards, Google, web2app, questionnaires, prescriptions, paid services or attachment transfer. Scope is the active patient platform.

Every tool has a closed schema and uses service.DecodeArgs. IDs are explicit nonempty strings at MCP, converted losslessly to the verified wire type. Reject blank, malformed, duplicate or unknown input before any request. Preserve the supplied text, reject whitespace-only, invalid UTF-8 or over 8 KiB. No guessing a recipient or choosing the first conversation. Read pages return whole records, explicit completeness and continuation within the §7 limit. Reject oversize single items safely.

Each write is a separate `Write:true` tool and each mutation endpoint declares the exact `AgentWriteTool`. Recheck identity and target in the same exclusive operation. Keep the existing requested/verified actor audit and a fixed outcome only. No subject line, message body, attachments, arbitrary error text or response dump in audit, logs or errors. No automatic retry of any mutation. If delivery is unknown tell the caller to check the conversation before acting. A failed audit after dispatch cannot undo a send. Every write commit adds a positive and negative named-grant case, an exact request assertion and a body-marker leak check using `writecheck.Check` from §7 against the plugin-local fake. **Fake portal only. No live sends in CODER commits. The owner alone makes the first live send.**

### Local request and response rules

- POST `/rest/fetch-all-classificators/` with `["MESSAGE_TYPE","MESSAGE_DIRECTION","MESSAGE_STATUS"]`. Response is `[{systemCode,classificatorCodes:[{id,code,name,type}]}]`. Resolve numeric IDs by system and code from this session. Use one immutable lookup per operation. This avoids stale mappings across re-login. Fields in FETCH filters carry string values. SAVE uses the observed numeric types.
- POST `/rest/general-request/`. Every operation requires HTTP success **and** `acknowledgment.responseCode == "ACC"`. ERR/REJ are refusals even on 200. Malformed success on a mutation means unknown. Keep `items` and `pagination{count,limit,offset,totalCount,useCount}` distinct. Use separate named endpoints with closed validators for each shape. Never allow DELETE or arbitrary filters.
- Read body `{mode:"FETCH",application:"PATIENT",filter:{type:"filter",element:[…],includeRelation:[…]},pagination:{limit,offset}}`. Use `{type:"field",name,value:[strings],partial:null}`, `{type:"and",element:[…]}` and `{type:"sort",name:"Message.insertTime",order:"desc"}` as captured. Relations exactly `["masterMessage","attachmentList","sentByPerson","sentToPerson","typeCode","insertedBy"]`. Derive person ID solely from fresh verified context.
- Inbound constrains `Message.directionCodeId` to HCP_PATIENT and `Message.sentToPersonId` to principal.id. Outbound uses PATIENT_HCP and `Message.sentByPersonId`. Inbox adds `Message.threadTop=true` and IN_PROGRESS `Message.statusCodeId`. For detail resolve `Message.id` with the same relations. A reply’s `masterMessageId` points to the root. Reject foreign, contradictory or incomplete scope. Thread output may include subject and content, never return embedded relation objects.
- Mutation body `{mode:"SAVE",items:[{type:"message",…}]}`. Omit unused properties. Require exactly one accepted ID at `items[0].id` for a sent receipt. All saves use `attachmentList:[]`. No implicit marking on reads.

## E21-T1. Freeze the patient contract (SENIOR with owner)

**Goal** — Supply missing protocol facts before assigning dependent rows.

**Files:** `services/health/providers/eperearstikeskus/README.md`, `services/health/providers/eperearstikeskus/testdata/{qr,context,fetch,thread}.json` (synthetic only).

**Do**

1. Record the missing QR and patient facts above, error envelopes and role matrix. Verify the benign empty-list filters, exact comparison of canonical codes and platform scope.
2. Document known versus synthetic message fields, order, pagination, special-workflow flags and status mapping. Record uncertainty about lifetime. Provide sanitized fixtures with no real identifiers or chat text. Mark each unresolved dependent row blocked.

**Tests:** Review anonymous 200, self, representative, missing terms, accepted empty and rejected fetch fixtures. Include a synthetic multi-page thread.

**Accept:** SENIOR checks that every enabled method has evidence and each open item gates only dependent work.

**Do not** send a message, mark as read, accept terms or switch platforms.

---

## E21-T2. Implement the local portal fake

**Goal** — Reproduce the session, dual cadence and shared-path behavior offline.

**Files:** `services/health/providers/eperearstikeskus/fake_test.go`, `services/health/providers/eperearstikeskus/login_test.go`.

**Do**

1. Build exact-origin handlers for the three QR posts, context, code tables and shared endpoint. Model jar issuance, stale frames and authenticated versus anonymous 200. Reject unexpected requests.
2. Add switchable synthetic roles, terms, duplicate classificators, ACC/ERR/REJ and stages of delivery. Keep test-only folder undiscovered.

**Tests:** `TestFakeRejectsWrongJar` denies cross-session status. `TestFakeSessionTimeout` returns explicit false. `TestFakeDistinguishesModes` records clean operation counts.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** put this site in the shared fakeportal or print raw bodies.

## E21-T3a. Log in through direct QR

**Goal** — Verify a self-only session without claiming a measured lifetime.

**Files:** `services/health/providers/eperearstikeskus/portal.pending`, `services/health/providers/eperearstikeskus/login.go`, `services/health/providers/eperearstikeskus/login_test.go`, `services/health/providers/eperearstikeskus/service.go`, `services/health/providers/eperearstikeskus/service_test.go`, `services/health/providers/eperearstikeskus/endpoints.go`, `services/health/providers/eperearstikeskus/endpoints_test.go`.

**Do**

1. Add marker. Declare direct QR POST keys for `/rest/authenticate/smart-id/qr/{init,refresh,status}`. Init `{"application":"PATIENT","uiModule":"DESKTOP"}`. Decode smartIdAuthenticateData status, qrCodeDataUri, qrRefreshIntervalMs 1000, statusPollIntervalMs 3000 and sessionId. Use T1 bodies, keep state private. Map confirmed pending/success explicitly.
2. GET `/rest/get-session-context/` for CompleteLogin, Liveness and VerifySelf. Explicit isAuthorizedUser=false expires, missing is malformed. Verify personalCode, principal.id and principal.personalCode plus representerPerson under T1 rules. Require termsOutput.termsAccepted true before data. Use Passive with local 4 min estimate, no automatic re-login on estimate alone. UI 14400/300 s is not a measured cap.

**Tests:** `TestFramesRotate` uses status at 3 s and no stale display. `TestNoChildDataAsSelf` refuses representative ambiguity. `TestAnonymous200` distinguishes missing flag. `TestTermsRequired` sends no data calls.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** accept terms, extend the session or register yet.

## E21-T3b. Read the doctor and build message codecs

**Goal** — Provide a useful first tool and verified shared data helpers.

**Files:** `services/health/providers/eperearstikeskus/tools.go`, `services/health/providers/eperearstikeskus/tools_test.go`, `services/health/providers/eperearstikeskus/context.go`, `services/health/providers/eperearstikeskus/context_test.go`, `services/health/providers/eperearstikeskus/classificators.go`, `services/health/providers/eperearstikeskus/classificators_test.go`, `services/health/providers/eperearstikeskus/request.go`, `services/health/providers/eperearstikeskus/request_test.go`, `services/health/providers/eperearstikeskus/endpoints.go`, `services/health/providers/eperearstikeskus/endpoints_test.go`, `services/health/providers/eperearstikeskus/service.go`, `services/health/providers/eperearstikeskus/service_test.go`.

**Do**

1. Implement `doctor({})` using a fresh verified context. Project gp ID, display name, profession, speciality and register ID/code for target confirmation. No personal codes, employee identifier, raw person data or guesses for a missing GP.
2. Implement per-operation code tables, ACC parser, canonical FETCH builder and validator per above. Require unique codes and IDs in each system. Bound limit/offset and reject wrong application, relation, unscoped patient or unsupported mode.

**Tests:** `TestDoctor` verifies patient and exact projection. `TestClassificatorsPerSession` changes IDs across logins. `TestWriteModeRejected` mutates FETCH to SAVE, SAVE_PARTIAL and DELETE. `TestRejectOnHTTP200` distinguishes ERR/REJ and malformed.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** hardcode numeric code IDs or return the raw context.

## E21-T3c. Register the QR portal

**Goal** — Connect one passing folder to the production catalog.

**Files:** `services/health/providers/eperearstikeskus/portal.go`, `services/health/providers/eperearstikeskus/portal_test.go`, `services/health/providers/eperearstikeskus/conformance_test.go`, `services/health/providers/eperearstikeskus/integration_test.go`, `services/health/providers/eperearstikeskus/portal.pending`, `catalog/providers_gen.go`.

**Do**

1. Add Plugin and Manifest, direct binding and measured cookie policy. Remove pending, run generate and keep only generated catalog outside the folder.
2. Run CheckProvider for doctor and CheckPortal with the local transport through enable, login, patient check, call, restart, expiry and disable.

**Tests:** `TestConformance` covers typed tool and refusal. `TestPortalLifecycle` checks cookie isolation and passive restart. `TestFullDirectLogin` sees only native origins.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && GOPROXY=off go run ./internal/portalgen generate -check && sh scripts/check-imports.sh`

**Do not** add hand registration or advertise unverified methods.

## E21-T4a. List both directions

**Goal** — Expose a bounded conversation list with honest coverage.

**Files:** `services/health/providers/eperearstikeskus/list.go`, `services/health/providers/eperearstikeskus/list_test.go`, `services/health/providers/eperearstikeskus/tools.go`, `services/health/providers/eperearstikeskus/tools_test.go`, `services/health/providers/eperearstikeskus/request.go`, `services/health/providers/eperearstikeskus/request_test.go`, `services/health/providers/eperearstikeskus/endpoints.go`, `services/health/providers/eperearstikeskus/endpoints_test.go`, `services/health/providers/eperearstikeskus/conformance_test.go`, `services/health/providers/eperearstikeskus/fake_test.go`.

**Do**

1. Implement `conversations({inbox?,limit?,offset?})`. Fetch both scoped streams. Merge by descending insertTime with deterministic ID tie-break, group by root, choose newest visible top and deduplicate. Apply both inbox constraints only when requested. Preserve archived and closed state, unread/in-progress indicators, subject, root and latest IDs.
2. Use bounded whole-item windows per §7. Compute offset after merging, never use a global offset independently on both streams. If scan budget cannot establish the requested window return explicit incomplete state. Cover empty ACC as empty on this platform only.

**Tests:** `TestBothDirections` verifies exact string filters and dynamic IDs. `TestInboxFilters` adds only the two constraints. `TestWholeItemPage` checks interleaving, duplicate roots and continuation. `TestStrictInput` rejects foreign person and classifier input.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** mark messages, infer a global empty history or mix another platform.

## E21-T4b. Read one thread and prove its latest message

**Goal** — Give reply a verified target resolved from patient-scoped history.

**Files:** `services/health/providers/eperearstikeskus/thread.go`, `services/health/providers/eperearstikeskus/thread_test.go`, `services/health/providers/eperearstikeskus/tools.go`, `services/health/providers/eperearstikeskus/tools_test.go`, `services/health/providers/eperearstikeskus/list.go`, `services/health/providers/eperearstikeskus/list_test.go`, `services/health/providers/eperearstikeskus/request.go`, `services/health/providers/eperearstikeskus/request_test.go`, `services/health/providers/eperearstikeskus/endpoints.go`, `services/health/providers/eperearstikeskus/endpoints_test.go`, `services/health/providers/eperearstikeskus/conformance_test.go`, `services/health/providers/eperearstikeskus/fake_test.go`.

**Do**

1. Implement `conversation({thread_id,limit?,offset?})`. Rebuild membership with bounded scoped reads across both directions, correlate root and master links. Fetch by Message.id only for a proved member and validate returned identity. Require T1 evidence to claim completeness. Refuse missing or conflicting rows.
2. Return stable chronological messages with ID, sender, insert/send time, subject, text, attachment names when known, and status. Expose latest ID and safe reply eligibility. Share resolver with reply, refusing partial, tied ambiguous, archived, closed, missing-routing and special-workflow cases.

**Tests:** `TestThreadChain` groups master and replies. `TestForeignThreadDenied` sends no guessed detail request. `TestIncompleteNoReply` covers pagination, ties and unsupported workflows. `TestNoImplicitRead` records zero mutations.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** interpret one row as proof of the whole thread or fetch an attachment URL.

## E21-T5. Send a new question

**Goal** — Let a granted agent address the verified current GP.

**Files:** `services/health/providers/eperearstikeskus/question.go`, `services/health/providers/eperearstikeskus/question_test.go`, `services/health/providers/eperearstikeskus/tools.go`, `services/health/providers/eperearstikeskus/tools_test.go`, `services/health/providers/eperearstikeskus/request.go`, `services/health/providers/eperearstikeskus/request_test.go`, `services/health/providers/eperearstikeskus/endpoints.go`, `services/health/providers/eperearstikeskus/endpoints_test.go`, `services/health/providers/eperearstikeskus/conformance_test.go`, `services/health/providers/eperearstikeskus/integration_test.go`, `services/health/providers/eperearstikeskus/fake_test.go`, `services/health/providers/eperearstikeskus/README.md`.

**Do**

1. Add `send_question({gp_id,register_id,subject,text})`. Require explicit matching GP and practice IDs as local guards from doctor. Reject blank subject or over 256 bytes. Re-read verified context and QUESTION in this operation. Document local guard fields.
2. POST one validated SAVE item with type message, typeCodeId=QUESTION ID, subject, content=text and attachmentList empty. Omit masterMessageId, sentToPersonId, registerId, personWardId and all extras. Server routes to the GP. Return accepted message ID only on ACC plus ID.

**Tests:** `TestSendQuestionExact` checks no routing overrides and one POST. `TestChangedDoctorNoSend` refuses stale GP or register. `TestQuestionAck` covers ACC missing ID, REJ and lost response without replay. `TestQuestionGrantAudit` checks named permission and no subject/body markers.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** select a GP silently or send a real test question.

## E21-T6a. Build and validate a reply

**Goal** — Derive every routing field from a verified thread snapshot.

**Files:** `services/health/providers/eperearstikeskus/reply.go`, `services/health/providers/eperearstikeskus/reply_test.go`, `services/health/providers/eperearstikeskus/thread.go`, `services/health/providers/eperearstikeskus/thread_test.go`, `services/health/providers/eperearstikeskus/request.go`, `services/health/providers/eperearstikeskus/request_test.go`, `services/health/providers/eperearstikeskus/fake_test.go`.

**Do**

1. Add the private builder for `reply({thread_id,previous_id,text})`. Require previous_id equals proven latest, including direction and patient scope. Reuse root title and root typeCode.code. Only when missing and orderedServiceId exists may type fall back to QUESTION. Resolve COMPLETED before sending.
2. Set content, empty attachments, root masterMessageId, last.registerId and sentToPersonId from last.sentByPersonId if inbound, otherwise last.sentToPersonId. Set crossCommunicationStatus true for orderedServiceId, otherwise last value or false. Build closed validators for SAVE and minimal completion.

**Tests:** `TestReplyRouting` checks both directions and ordered service fallback. `TestStalePrevious` refuses changed latest, wrong patient and missing recipient. `TestSpecialThreadRefused` covers asthma tests, prescriptions and paid services. `TestCompletionShape` rejects extra fields.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** register or dispatch the reply yet.

## E21-T6b. Deliver the reply and complete the previous item

**Goal** — Return an unambiguous receipt even if the second mutation fails.

**Files:** `services/health/providers/eperearstikeskus/reply.go`, `services/health/providers/eperearstikeskus/reply_test.go`, `services/health/providers/eperearstikeskus/tools.go`, `services/health/providers/eperearstikeskus/tools_test.go`, `services/health/providers/eperearstikeskus/endpoints.go`, `services/health/providers/eperearstikeskus/endpoints_test.go`, `services/health/providers/eperearstikeskus/conformance_test.go`, `services/health/providers/eperearstikeskus/integration_test.go`, `services/health/providers/eperearstikeskus/fake_test.go`, `services/health/providers/eperearstikeskus/README.md`.

**Do**

1. Register reply and two independent named-write endpoints. Re-resolve in the same operation. Submit SAVE once. Only on ACC plus a valid new ID issue one `{mode:"SAVE_PARTIAL",items:[{type:"message",id:previous_id,statusCodeId:COMPLETED_ID}]}`.
2. Report sent with new ID and completion state. On follow-up rejection or uncertainty preserve accepted ID and partial outcome. On unconfirmed first send never mark the previous item. Include a warning to inspect the thread before acting.

**Tests:** `TestReplyThenComplete` asserts order, IDs and two requests. `TestRejectedNoCompletion` covers ERR, malformed and timeout. `TestPartialReplyReceipt` returns accepted ID and partial audit without resend. `TestReplyGrantAudit` forbids sibling write grant and scans markers.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** expose a standalone mark-read tool or repeat either POST.

## E21-T7. Enable native Mobile-ID after verification

**Goal** — Reuse the shared direct push runner with the measured native format.

**Files:** `services/health/providers/eperearstikeskus/login.go`, `services/health/providers/eperearstikeskus/login_test.go`, `services/health/providers/eperearstikeskus/portal.go`, `services/health/providers/eperearstikeskus/portal_test.go`, `services/health/providers/eperearstikeskus/fake_test.go`, `services/health/providers/eperearstikeskus/integration_test.go`, `services/health/providers/eperearstikeskus/README.md`.

**Do**

1. After T1 supplement, use POST `/rest/authenticate/mob-id/` with number, personalCode, application PATIENT, uiModule DESKTOP, mode INIT then STATUS. Parse confirmed mobileAuthenticateData status and comparison fields.
2. Advertise only on evidence. Cover saved owner inputs and the same-person pin. Run full method kit.

**Tests:** `TestMobileInitAndStatus` sends exactly one INIT then only STATUS. `TestCodeRequired` fails without verified comparison. `TestMobileContactPrivacy` sees no values in views.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** invent field names or advertise classic Smart-ID.

## E21-T8a. Add an optional direct card codec

**Goal** — Reuse E17 only for verified native challenge pairs.

**Files:** `providers/direct/card.go`, `providers/direct/card_test.go`, `providers/direct/direct.go`, `providers/direct/direct_test.go`.

**Do**

1. Implement §6 CardFlow once native proof mapping is approved. Request one origin-bound proof, validate completion and return SessionInJar.
2. Keep unsupported configurations absent and exercise cancellation before proof.

**Tests:** `TestNativeNonceSingleUse` rejects replay. `TestNoTARARequest` checks exact native issuer. `TestCardNotOfferedWithoutProof` covers nil configuration.

**Accept:** `GOPROXY=off go test -race -count=1 ./providers/direct && sh scripts/check-imports.sh`

**Do not** reuse a TARA nonce or touch hardware.

## E21-T8b. Bind the native card capability

**Goal** — Enable card login only with measured patient authentication.

**Files:** `services/health/providers/eperearstikeskus/login.go`, `services/health/providers/eperearstikeskus/login_test.go`, `services/health/providers/eperearstikeskus/portal.go`, `services/health/providers/eperearstikeskus/portal_test.go`, `services/health/providers/eperearstikeskus/fake_test.go`, `services/health/providers/eperearstikeskus/integration_test.go`, `services/health/providers/eperearstikeskus/README.md`.

**Do**

1. Use T1 supplement for `/rest/authenticate/id-card/challenge` and `/rest/authenticate/id-card/auth`. Bind typed challenge and completion to direct.CardFlow.
2. Run the lifecycle with a fake signer, verified same-person proof and explicit opt-in.

**Tests:** `TestNativeCardPortal` checks origin and patient. `TestNativeCardRefusal` refuses missing nonce and prevents agent card use.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** introduce signing logic in the plugin.

## E21-T9. Review the first owner delivery (SENIOR with owner)

**Goal** — Check synthetic assumptions against redacted owner observations.

**Files:** `services/health/providers/eperearstikeskus/README.md` only.

**Do**

1. Review the active platform and actual message fields from an owner-selected existing thread when available.
2. Only the owner may choose and initiate a genuine first send. Record acknowledgment and previous-completion semantics without message content.

**Tests:** Review empty state versus wrong platform, sender mapping and receipt outcomes.

**Accept:** Record verified and still unverified paths separately. Gate unsupported branches.

**Do not** generate a test message or retain patient data.

---

## Additions (owner, 2026-12-16) — family-practice platform

These changes override the matching rows. Use E19 Additions and contracts §§4, 6, 9 and 11. The plugin stays self-only.

- **T1, SENIOR evidence (2026-12-16).** The owner found Perekliinik OÜ in the public `GET /egp_core/rest/get-padi-institutions/` results at Pelgulinna and Kiili. A name with multiple branches does not identify a patient, registration or unique route. Use only as advisory evidence. Record independently verified, unambiguous organizationRegCode mappings in the plugin README before claiming them. Leave PracticeRegCodes and Codes empty until independently measured. No patient links, invented identifiers, live directory fetches or copied production responses in CODER fixtures.
- **Source boundary.** HF1 overview and profile practitioner data, plus Health connect and daily reads, are primary for SELF and children. A denied sibling part cannot enable fallback. E19 supports an owner statement after a verified practitioner refusal. A future represented-person path must establish the representation, switch and read back the active patient separately from the principal before any practice evidence. No new child calls in this epic.
- **T3c** adds `Manifest.Policy.Platforms.Hosts` for `eperearstikeskus.ee` in the existing `portal.go`. Use the existing `conformance_test.go` for `TestPlatformClaims`. Check exact normalized matches, no sibling brand or suffix matches, empty unmeasured Codes and PracticeRegCodes, and catalog collision rejection. Check that the host wins over another practice claim, and only a verified exact practice number can provide a secondary match when no host matches. Claims do not add HTTP origins.
- Insert the next row after T3c. Only a later authorized Health check can resolve a hint. The tool never requests that check.

---

## E21-T3d. Report a possible practice change

**Goal** — Flag a verified mismatch on the matched patient’s current route.

**Files:** `services/health/providers/eperearstikeskus/context.go`, `services/health/providers/eperearstikeskus/context_test.go`, `services/health/providers/eperearstikeskus/service.go`, `services/health/providers/eperearstikeskus/service_test.go`, `services/health/providers/eperearstikeskus/integration_test.go`, `services/health/providers/eperearstikeskus/fake_test.go`, `services/health/providers/eperearstikeskus/README.md`.

**Do**

1. Use the already verified self context and the existing doctor read. Through tara.ReportPractice supply only the measured comparable practice and GP identifiers. Verify whether register.code and gp.employeeCode correspond to Health identifiers before comparing. Local register.id and gp.id alone are not national identifiers.
2. If an authoritative self context positively identifies a different GP or practice than the proven linked one, report a hint. Skip absent, ambiguous, representative or unsupported evidence. With no crosswalk, exercise the verified case only in a synthetic fixture and keep live matching by identifiers disabled.

**Tests:** `TestPracticeHint` checks changed verified GP and practice individually. `TestNoGuessFromLocalID` ignores incomparable local IDs and a different patient. `TestHintCannotReplaceDoctor` keeps timestamps, history and permissions intact. `TestPublicBranchAdvisoryOnly` uses synthetic branch names for one practice in the local fake. Without a verified host or practice number the result stays unmatched. A public name alone cannot produce a hint, identify a patient or grant access.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/providers/eperearstikeskus && sh scripts/check-imports.sh`

**Do not** add a request, switch platform, mark a GP change, disable a grant, start login or send a message.

## Additions (owner, 2026-12-16): message another practice's doctor, about a child

The owner's children are registered at a practice other than the owner's. e-Perearstikeskus cannot switch person. The supported path is the site's "Message to another doctor" (cross-communication). The full wire contract is in `HANDOFF-eperearstikeskus.md`, section "Children and doctors at another practice". Add after the existing write tasks, each one commit, fake portal only:

- **T-x1, reads:**
  - `institutions` (search over `GET /rest/get-padi-institutions/`, cached for the session);
  - `doctors(institution_id)` (`GET /rest/general-request/institutions/{id}/employees`).

  Strict input, typed output. No personal data beyond doctor names and professions.
- **T-x2, write `message_other_doctor`:**
  - Explicit institution id, employee id, title and text.
  - SAVE message with `sentToPersonId`=employeeId, `registerId`=employee registerId, `crossCommunicationStatus:true`, type QUESTION, and the site's subject format. Text ≤3000 characters.
  - Optional `about_person`, taken from the identity registry, appends name, personal code and relation as the site asks.
  - Ignore the form's `isPremium`/paid fields: the owner's flow has no paid step.
  - Audit without the body.
- **T-x3, reply in a cross thread:** the reply rules in the handoff (no complete-previous; `sentToPersonId` omitted without `orderedServiceId`).
- **Care registry hook:** a child whose health practice maps to an e-Perearstikeskus institution resolves to that institution and GP employee. The match is advisory; the owner confirms once, then it is stored.

**Tests:**
- `TestCrossMessageBody` (exact JSON);
- `TestAboutPersonFromRegistry`;
- `TestNoPremiumFields` (the body carries no premium/paid fields);
- `TestCrossReplyNoCompletePrevious`;
- `TestDoctorsStrictInput`.

## Additions (senior, 2026-12-18): E21-T1 frozen; corrections from the sanitized captures

The contract is `services/health/providers/eperearstikeskus/README.md` with fixtures in its `testdata/`. Where it and this plan differ, the README wins:
- An anonymous context answers HTTP 200 with `isAuthorizedUser: null`, not `false`. Only `true` means logged in; `null` or `false` means not logged in; a missing key is malformed. `TestAnonymous200` (T3a) and `TestFakeSessionTimeout` (T2) assert this rule, not "explicit false".
- A data request without a session gets HTTP 403 with a non-JSON body, not an HTTP 200 envelope. Accepted reads echo the filter with `mode:"OK"`; `totalCount` may be `null`.
- **O1 is closed (2026-12-28)** by the site's public code: `status` and `refresh` send the init body, and `sessionId` is never sent back. E21-T2 and E21-T3a are no longer blocked. See the README, section Login.

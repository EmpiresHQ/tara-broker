# perearst24 plugin: integration contract (E22-T1)

**Lets an AI assistant read and answer the owner's chats with the family doctor or nurse on `www.perearst24.ee` (Certific "PRM").**

State: contract only, no code. Disabled by default and self-only. Plan: [E22](../../../../docs/plan/E22-dokobit-perearst24.md). Login goes through the [Dokobit provider](../../../../providers/dokobit/README.md).

Sources: the owner handoff `HANDOFF-perearst24.md` (recon 2026-12-16 with the owner's login; only shapes, counts and enum words were recorded) and the owner Additions at the end of E22. "Unknown" means neither source measured it. Do not fill it in by guessing. Fixtures in `testdata/` are synthetic: the field names and shapes come from those sources, but every value is invented.

## Origin and request headers

- Production host: `https://www.perearst24.ee` only. Keep the host a constructor parameter for fakes. The same SPA build serves four other brands (emo24.ee, earsts.lv, eorvosirendelo.hu, mojakonsultacja.pl). They are out of scope and must get no cookies.
- Every portal request sends `Accept: application/json`, `Content-Type: application/json` and `Origin: https://www.perearst24.ee`.
- Config and login live under `/api`. Patient data lives under `/api/prm/patient`. Never call `/api/prm/clinic/*` or `/api/prm/misp/*` (staff side), `/api/persons`, the websocket `wss://<host>/api/ws-prm`, the AI questionnaire, upload or file URLs.
- Dokobit origin: `https://id.dokobit.com`. The portal names it in config (`dokobitApiPath`).
- Registered Dokobit `origin_host` for a broker widget page: **unknown**. No origin is registered or approved. One manual widget login worked from a throwaway page that was not on the portal's origin. That proves nothing per method or for a production origin. The headless path (below) needs no widget origin. For classic Smart-ID, which `Origin`/`Referer` id.dokobit.com receives was not recorded (the handoff names only `X-Requested-With: XMLHttpRequest`); the measured ID card exchange sends `Origin: https://www.perearst24.ee` on its Dokobit calls.

## Config: `GET /api/config`

- Required before minting: `prmFeatures.DOKOBIT_LOGIN_ENABLED: true` and exactly `dokobitApiPath: "https://id.dokobit.com"`. `EIDEASY_LOGIN_ENABLED` is false for EE, and email/password login is off. Use neither.
- Anonymous: 200 with `loggedInUser: null`.
- Logged in: `loggedInUser{id, personId, firstName, surname, personalCode, birthDate, sex, email, phoneNumber, locale, permissions[], state, incompleteProfile, mfaEnabled, countryCode}`. The enum values of `sex`, `state` and `permissions` are unknown.
- A 200 with the `loggedInUser` key missing, or a user without `personId` or `personalCode`, is malformed. It is not anonymous.

## Login: mint, Dokobit, finish

1. `POST /api/dokobit-session` with no body. The Additions say "(empty JSON)". The plan fixes no body. Whether the portal accepts both is unknown. The response is `{sessionToken}`, and the portal sets a pre-auth `CERTIFIC_SESSION_ID` cookie in the attempt's jar.
2. Dokobit approval with `sessionToken`. For the headless classic Smart-ID path, the local ID card Web eID exchange and the widget, see the provider README. It ends with a one-time token: `secretToken` (headless status or card login) or the widget callback's return token.
3. `POST /api/login/dokobit` on **the same jar** with `{"dokobitReturnToken": <token>, "locale": "et"}`. The response is 200 and the cookies are `CERTIFIC_SESSION_ID` and `x-auth`. For classic Smart-ID the body is unknown and the finish stays status-only. For the ID card the finish is checked: exactly HTTP 200 and a JSON object carrying all of `expiration`, `subject` and `userClaim`; an empty 200, a missing key, malformed JSON or any other status publishes no session.
4. `GET /api/config` again. `loggedInUser` must be non-null, and `loggedInUser.personalCode` must equal the code used. That is the self proof (measured). Bind the principal to that verified personalCode.

The pre-auth cookie is not proof of login. Never promote it. Whether `CERTIFIC_SESSION_ID` changes value at step 3 is **unknown**. So are the cookie paths, Domain, Secure, HttpOnly and SameSite. Promote only the two cookie names seen after step 3, and only once step 4 passes.

Session binding, as measured: posting the `sessionToken` instead of the `secretToken` at step 3 gives 500. Not measured: a token from another mint or jar, a replayed token, or finishing on a fresh jar. The broker must refuse each of these locally before any request (fixtures `login.json` → `swapped_token`, `replay`, `fresh_jar`).

Redirect variant: `POST /api/dokobit-session/redirect {state}` → `{url}` on id.dokobit.com. It returns to the portal SPA at `/login/dokobit/redirect?session_token&state`. Not tried. Its only return target is the portal SPA, so it stays unavailable (E22-T5).

Logout is `POST /api/logout`. Extend is `POST /api/login/extend` with no body. What extend buys is unknown, so do not call it.

## Expiry and local budget

- Measured once (2026-12-16): login at 12:25. A `GET /api/prm/patient/e-contacts` once a minute, without extend, stayed alive until 22:23. At 22:24 the answer was **401**. That is a hard cap of about 10 h no matter how active the session is. One sample.
- Signs of expiry: 401 on a patient path, or `loggedInUser: null` on 200 from config. Config was observed anonymous only before login. Its answer at the moment of expiry was not recorded.
- **Conservative local budget: 9 h from login** (the 10 h cap minus a 1 h margin). Use Passive liveness. Re-login before the budget runs out. No keepalive.

## Patient scope and membership

- The patient is `loggedInUser.personId`. Never use `loggedInUser.id`, which is a different value (fixtures keep them distinct). Never take it from `/api/persons`, which lists only represented people and is empty for the owner.
- Never put personalCode or phoneNumber in a patient URL or result.
- Self-only membership evidence: a conversation belongs to the owner when it appears in the `/e-contacts` list of a session whose config principal is the verified owner. `patientName` is for display only. Never match a patient by name.
- Other patients: the owner represents nobody, so whether the list can mix in a represented person's conversations is **unknown**. A config whose personalCode is not the owner's refuses everything. A conversation ID that is not in the verified list gets no request (`contacts.json` → `foreign_id_lookup`, `config.json` → `other_person`).

## Conversations: `GET /api/prm/patient/e-contacts[?size=&page=]`

- Response: `{eContacts:[...]}`. Each entry has `id, clinicId, clinicName, patientName, status, type, waitingFor, flow, feedbackNeeded, createdAt, creator{firstName, surname}, actions[]`. Each action has `id, type, party, question, createdAt, creator`.
- Values seen: `status` SUBMITTED or COMPLETED. `type` such as OTHER_PROBLEM or REQUEST_LABS. `waitingFor` PATIENT or null. `flow` PATIENT_TO_CLINIC. `action.type` INFO or INQUIRY. `action.party` CLINIC or PATIENT. `waitingFor: PATIENT` means the clinic asked and waits for the patient.
- Pagination and order: `size` and `page` are optional. **Unknown:** the page base (0 or 1), the default and maximum size, the server order, and whether a total is returned. Sort locally by `createdAt`, newest first. Report a full page as possibly incomplete.

## Timeline: `GET /api/prm/patient/e-contacts/{id}/timeline`

- Response: `eContact{status, type, clinicName, waitingFor, flow, canClose, createdAt, creator}`, `timelinePoints[]` in order, and `latestAction{id}`.
- Each point has `type` (PATIENT or CLINIC: who wrote it), `text, actorName, createdAt, creator{firstName, surname}, patient{firstName, surname}, files[]{id, name, mimeType, url, pending, scanResult}`.
- Keep the point order. Strip `files[].url` and never fetch it. Fetching it and the `scanResult` values were not checked.

## Clinics and types

- `GET /api/prm/patient/clinics?personId=<loggedInUser.personId>&locale=et` → `clinics[]{id, name, slug, open, member, websites, eContactTypes[]}`. Only `member: true` clinics count. A clinic's `eContactTypes[]` are its allowed `eContactType` values.
- `GET /api/prm/patient/e-contact-types?locale=et` → `eContactTypesImproved[]{id, label}`. Join by id for labels. **Unknown:** whether the `eContactTypes[]` entries are plain id strings.
- The owner's clinic shows `open: false`. Its meaning is **unknown**, maybe "not taking new conversations". Keep it as observed.
- Verified registry-code mappings: none. The public clinic directory gives only a name alias. That is advisory and proves nothing. PracticeRegCodes and Codes stay empty.

### Practice-change hints

- Each clinics read reports practice evidence through `tara.ReportPractice` from the already fetched self-scoped clinics answer, before the member list is filtered. It adds no portal request.
- The local practice key is the portal clinic id as a decimal string. A national practice registration is supplied only through the reviewed crosswalk in `clinics.go`; the production table is empty until E22-T9 records an unambiguous mapping, and an invalid or unmeasured entry is no evidence.
- A `member: true` row is reported as member evidence and an explicit `member: false` row as former membership of that local clinic key, including the verified registration when the crosswalk has one. The core's store links the local key from a matching same-namespace registration; an explicit `member: false` for that linked clinic sets only the route's advisory stale hint, and a verified matching registration on that first read establishes the exact match and hint without any prior membership observation. Any answer with more than one `member: true` row is ambiguous, even when only one row has a crosswalk entry, so no mapped registration is reported as current-practice evidence.
- Unrelated nonmembers, missing rows, `open: false`, unrelated brands and uncertain evidence are ignored. Never compare the portal clinic id directly with a national practice registration code, infer membership from the `open` flag, or treat a public clinic name alias as proof. A name alias alone cannot produce a hint, identify a patient or grant access.
- The hint never changes the stored GP, route, dates, grants or portal session and starts no login, platform switch or message.

## ID wire types

**Unknown** for every ID: contact, clinic, action, personId, user id and file id. The handoff recorded field names, not JSON types. The fixtures use JSON numbers as a synthetic assumption. A decoder must reject the other JSON type, with no coercion, until a measurement settles it. MCP takes IDs as nonempty strings.

## Writes (shapes come from the site's code; none was exercised)

All four are `POST` under `/api/prm/patient`. File-ID arrays are always `[]`.

| Tool | When | Path | Body |
|---|---|---|---|
| `send_message` | contact SUBMITTED and open | `/e-contacts/{id}/info` | `{infoText, infoFileIds:[]}` |
| `send_message` | contact COMPLETED | `/e-contacts/{id}/reopen` | `{infoText, infoFileIds:[]}` |
| `answer_question` | `waitingFor: PATIENT` and current inquiry | `/actions/{actionId}/inquiry/complete` | `{answer, answerFileIds:[]}` |
| `new_conversation` | explicit member clinic and its allowed type | `/e-contacts/fallback` | `{eContactType, patientPersonId, clinicId, text, fileIds:[], aiQuestionnaireId:null, sickLeaveType:null}` |

The open conversation's state is SUBMITTED with `canClose`. Whether `canClose` means open is unknown. Refuse any state other than SUBMITTED or COMPLETED.

Action correlation, a local rule (the portal's semantics are not measured): answer only when the contact is in the verified list, `waitingFor` is PATIENT, the timeline's `latestAction.id` equals the caller's `action_id`, and that ID is an action of **the same contact** with `type: INQUIRY` and `party: CLINIC`. Refetch right before the POST. Never pick an action by its position in the array.

Delivery responses: **unknown for all four routes.** No success or error body has been seen. Until T9 records an observed acknowledgment, map outcomes conservatively and never retry:

- A 2xx response before the deadline → `submitted`. Do not parse the body. Return a new conversation ID only if a measured response proves one; none does so far.
- A 4xx response, including a possible `open:false` refusal of `fallback` → `refused`, with a fixed text and no portal text.
- A 5xx response, a timeout, a transport error after dispatch, or a body that cannot be read → `delivery_unknown`: "check the conversation before acting".
- A refusal or lost reply on `info` never falls back to `reopen`, and the reverse holds too. `inquiry/complete` never falls back to `info`.

### send_message (implemented, E22-T8a)

`send_message({conversation_id,text})` is a separate `Write: true` tool bound only to the two named write endpoints `info` and `reopen`. It validates its closed arguments before any request: the conversation id is a nonempty canonical decimal string, and the text is preserved exactly, must be nonblank valid UTF-8 and at most 8192 bytes.

It reads the fresh config identity, the bounded self-only membership list and the conversation timeline before choosing one route:

- `waitingFor: PATIENT` (the timeline confirms the same state): refused with a fixed `bad_request` direction to `answer_question`; no POST is sent.
- confirmed open `SUBMITTED`: one `POST /api/prm/patient/e-contacts/{id}/info`.
- `COMPLETED` with no waiting inquiry: one `POST /api/prm/patient/e-contacts/{id}/reopen`.
- any other or conflicting state (including a timeline that disagrees with the membership record or a completed contact awaiting the patient): refused before any POST.

Both endpoints accept exactly `{"infoText": <text>, "infoFileIds": []}` and their declared body validators enforce that exact shape. A confirmed 2xx with an empty or syntactically valid JSON body returns `service.Delivery{status: "sent", conversation_id, operation}` with operation `info` or `reopen`; the body is never decoded and no new conversation id is invented. A 4xx is the fixed refusal `resource_denied: the portal refused this request`. A 5xx, redirect or other unknown status, timeout, transport error after dispatch, unreadable body or unexpected client error becomes the fixed `delivery_unknown` error ("delivery unknown, check the conversation before sending again") with exactly one dispatch. A refusal or lost reply never retries and never calls the alternate endpoint. Message text, subject and portal response text never enter audit, logs or errors; the fake verifies the exact request shape and no test sends to a real portal.

### answer_question (implemented, E22-T8b)

`answer_question({conversation_id,action_id,text})` is a separate `Write: true` tool bound only to the single named write endpoint `inquiry-complete`: `POST /api/prm/patient/actions/{actionId}/inquiry/complete`. It validates its closed arguments before any request: `conversation_id` and `action_id` are canonical positive decimal strings, and `text` is preserved exactly, must be nonblank valid UTF-8 and at most 8192 bytes.

It refetches the fresh config identity, the bounded self-only membership list and the conversation timeline immediately before the mutation, and refuses without any POST when:

- the conversation is not in the verified member list (`resource_denied`, no timeline read);
- the contact is not `waitingFor: PATIENT` (`bad_request: no question awaits the patient`, no timeline read);
- the contact is `COMPLETED` while still reporting `waitingFor: PATIENT` (`upstream_failure: inconsistent answer`, no timeline read or POST);
- the timeline's `latestAction.id` is not the caller's `action_id` (`bad_request: the question is no longer current`);
- that latest action id is not exactly one action across the whole verified membership list, belonging to the selected contact, with `type: INQUIRY` and `party: CLINIC` (`upstream_failure: inconsistent answer`); a missing, duplicate, shared or other-contact action is refused with no POST;
- the timeline's `eContact` disagrees with the verified membership record (the existing inconsistent-answer refusal).

The completion endpoint accepts exactly `{"answer": <text>, "answerFileIds": []}` and its declared body validator enforces that exact shape. A confirmed 2xx with an empty or syntactically valid JSON body returns `service.Delivery{status: "sent", conversation_id, action_id, operation: "inquiry-complete"}`; the body is never decoded. A 4xx is the fixed `resource_denied: the portal refused this request`. A 5xx, redirect or other unknown status, timeout, transport error after dispatch, unreadable body or unexpected client error becomes the fixed `delivery_unknown` error with exactly one dispatch. A refusal or lost reply never retries and never falls back to `info`, `reopen` or the fallback route. Answer text and portal response text never enter audit, logs or errors; the fake validates the exact completion body and `TestAnswerGrantAudit` runs `writecheck.Check` over the real router and audit rows.

### new_conversation (implemented, E22-T8c)

`new_conversation({clinic_id,e_contact_type,text})` is a separate `Write: true` tool bound only to the single named fallback endpoint `fallback`: `POST /api/prm/patient/e-contacts/fallback`. It validates its closed arguments before any request: `clinic_id` is a nonempty canonical positive decimal string, `e_contact_type` is a valid explicit type id, and `text` is preserved exactly, must be nonblank valid UTF-8 and at most 8192 bytes. Patient overrides (`patientPersonId`, `patient_person_id` or any other unknown key) are refused as invalid arguments before any request.

It refetches GET `/api/config` for the verified owner and uses the fresh `loggedInUser.personId` (never `loggedInUser.id`) for both the clinics query and `patientPersonId` in the write body. It reads the owner-scoped clinics and improved contact types, reports practice evidence from the fetched clinics answer, and requires an explicitly named `member: true` clinic and one of that clinic's own allowed labelled types. A non-member, unknown, ambiguous or missing-label answer is refused before any POST. The observed `open: false` flag is preserved as observed and is never used to infer a local refusal or grant; a portal refusal is reported below.

The fallback endpoint accepts exactly `{"eContactType": <type>, "patientPersonId": <fresh personId>, "clinicId": <clinic>, "text": <text>, "fileIds": [], "aiQuestionnaireId": null, "sickLeaveType": null}` and its declared body validator enforces that exact seven-key shape, positive integer IDs, both explicit nulls and no AI questionnaire flow. The request is sent once. A confirmed 2xx with an empty or syntactically valid JSON body returns `service.Delivery{status: "sent", operation: "fallback"}`; the body is never decoded and no conversation id is invented because no response shape has been measured. A 4xx refusal (including a possible `open: false` refusal) is the fixed `resource_denied: the portal refused this request` with no portal text. A 5xx, redirect or other unknown status, timeout, transport error after dispatch, unreadable body or unexpected client error becomes the fixed `delivery_unknown` error ("delivery unknown, check the conversation before sending again") with exactly one dispatch. No refusal or lost reply retries, falls back to another route or invokes an AI questionnaire. Message text and portal response text never enter audit, logs or errors; the fake validates the exact fallback body and `TestFallbackGrantAudit` runs `writecheck.Check` over the real router and audit rows.

## Per-method support for this tenant

| Method | Headless (plain HTTP, stored inputs) | Widget in a broker page | Agent may start a stored push with no new owner form |
|---|---|---|---|
| Smart-ID classic (personal code + compare) | **pass**: 3 live pushes, the third end to end with self proof | unknown: one manual login on a throwaway origin; no approved `origin_host` | **pass**: stored personal code, no browser, no re-entry |
| Smart-ID QR | blocked: `data-smart-id-qr` is empty, QR is off for the tenant | blocked: no QR observed | blocked |
| Mobile-ID | unknown: form shape known, not exercised | unknown | unknown |
| ID card | pass: Web eID challenge/login on `id.dokobit.com`, signed over the portal origin, measured live once 2026-12-28; local card helper with the same switch, guards and PIN1 enrolment as other card portals | blocked: unchanged widget only; a widget card cannot reach the E17 helper | blocked: no stored push for the card |

Production registration has two proven methods: **headless classic Smart-ID** and the **local ID card through Dokobit Web eID** (measured live once 2026-12-28). QR and Mobile-ID stay unoffered until measured.

## Open items

1. Contracts §6 has only `dokobit.Embedded` (widget), and says "the daemon never ... calls a guessed endpoint". The headless classic path calls id.dokobit.com from Go, using URLs taken from the form config. It needs a contracts change and a CODER binding row. Gates **T4a, T4b, T7a, T7c**.
2. Registered `origin_host`, per-method restriction of the widget, and callback vs hosted return. Gates **T2b, T3, T4a, T5, T9**. Not needed for headless Smart-ID.
3. Cookie flags and paths, `CERTIFIC_SESSION_ID` rotation at finish, and how the portal answers a swapped, replayed or fresh-jar token. Gates **T6, T7a**.
4. Mobile-ID cell. Gate its offer in **T4a/T4b, T7c**. The ID card cell is measured for the headless local card path (task 054).
5. The page base, size limits and order of `/e-contacts`. Gates **T7b**.
6. Whether the list can contain represented persons' conversations. Gates **T7b** (membership), **T7d, T8a–T8c**.
7. ID JSON types. Gate **T7b, T7d, T7e, T8a–T8c**.
8. The `eContactTypes[]` element shape. Gates **T7e, T8c**.
9. The delivery responses for all four writes, and the meaning of `open:false`. Gate **T8a, T8b, T8c**. Resolved only by T9 after an owner-chosen genuine send.
10. What `/api/login/extend` buys, and config's answer at expiry. Gate the budget in **T7a, T7c**. Until then the budget is 9 h and there is no extend.
11. The empty versus `{}` mint body. Gates **T6, T7a** (the fake must accept only the chosen form).
12. Dokobit `status:"error"` reasons (refusal vs timeout). They are not separable from the evidence without reading `message`, which must never be surfaced. Gates **T4a/T4b**.

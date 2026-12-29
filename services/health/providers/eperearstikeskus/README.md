# e-Perearstikeskus provider: frozen patient contract (E21-T1)

Plugin `eperearstikeskus`, category `health/providers`, default disabled. Production
origin `https://eperearstikeskus.ee`, backend prefix `/egp_core` on every REST path.
Self-only. This file is the contract the E21 CODER rows build against and the reference
for the implemented tools. Login, reading and sending are implemented against synthetic
fixtures but are not yet confirmed live; the owner makes the first live login and the
first live send.

Sources (all owner-run, 2026-12-16/17, no daemon traffic):

- `HANDOFF` = `HANDOFF-eperearstikeskus.md` (owner handoff, wire shapes from the bundle
  plus live reads);
- `RECON` = `RECON-eperearstikeskus.md` (bundle recon plus one Smart-ID QR login);
- `EVID` = sanitized captures `evidence/eperearstikeskus/{context.anonymous,context.self,
  fetch.anonymous,fetch.empty_ok,fetch.unscoped_rejected,classificators.MESSAGE}.json`.
  In EVID every number is a placeholder and every identifier string is replaced, so
  EVID proves key sets, JSON types, nulls, booleans and enum words, never equality of
  values.

Labels below: **measured** (live, in RECON/HANDOFF/EVID), **code** (read from the
site's JavaScript, not seen live), **unknown** (no evidence; the dependent row is
blocked). Fixtures in `testdata/` are synthetic; their values prove nothing.

## Transport

- Headers `Content-Type: application/json`, `Accept: application/json`,
  `Origin: https://eperearstikeskus.ee`. No CSRF header needed (measured).
- Cookies (measured live 2026-12-29 for QR init and card challenge alike):
  - `JSESSIONID`, path `/egp_core`, `HttpOnly`, session cookie, **without** `Secure`.
  - `AWSALB`, path `/`, `Expires` seven days, **without** `Secure`. It is needed: eight
    `get-session-context` reads with `JSESSIONID` alone gave four logged in and four
    logged out; with the balancer cookies all eight were logged in.
  - `AWSALBCORS`, path `/`, `Expires` seven days, `SameSite=None`, `Secure`. It is not
    needed.
- Cookie policy (measured 2026-12-29): the required host-only `JSESSIONID` at path
  `/egp_core` and the optional host-only `AWSALB` at path `/` are declared and promoted.
  Both are accepted without `Secure` from the https portal and stored as `Secure`
  (`UpgradeSecure`), so neither travels over plain http. `AWSALB` is not required so the
  portal may drop its balancer. `AWSALBCORS` is not declared. A wrong path or host is
  still refused.
- One private jar per login attempt; the session is bound by the jar. The context body
  echoes `jSessionId`, `sessionId` and `authSessionId` (EVID): secrets, never logged,
  stored or returned.

## Login

### Smart-ID QR (direct, measured: owner login 2026-12-16)

| Step | Request | Response |
| --- | --- | --- |
| init | `POST /egp_core/rest/authenticate/smart-id/qr/init` `{"application":"PATIENT","uiModule":"DESKTOP"}` | `smartIdAuthenticateData{status:"OUTSTANDING_TRANSACTION", qrCodeDataUri:"data:image/png;base64,…", qrRefreshIntervalMs:1000, statusPollIntervalMs:3000, sessionId}` |
| refresh | `POST …/smart-id/qr/refresh`, same body as init (RECON) | new `qrCodeDataUri` |
| status | `POST …/smart-id/qr/status` | `status` becomes `USER_AUTHENTICATED` |

- Cadence: a new frame every 1000 ms; a frame older than one second is refused by the
  phone, so show only the newest. Status every 3000 ms. Both intervals come from the
  init response; treat other values as malformed until seen.
- The QR is a server-rendered PNG, not a link the broker renders.
- Terminal failures: `acknowledgment.responseCode` other than `ACC`, with codes
  `USER_REFUSED`, `SESSION_TIMEOUT`, `SMART_006` (RECON). A non-ACC acknowledgment wins
  over a success-looking payload.
- **O1, code (2026-12-28, public script `main-54FNSEOJ.js`, no login):**
  - `status` and `refresh` send the same body, `{"application":"PATIENT","uiModule":"DESKTOP"}`.
    `sessionId` is never sent back: the jar carries the session.
  - The site's `init` body now has a third key, `appServiceType`; its value was not
    determined. The measured login of 2026-12-16 worked without it. Send the measured body.
  - Every auth response has a top-level `acknowledgment`. It is a success only with HTTP
    200 and `acknowledgment.responseCode == "ACC"`; the data is in `smartIdAuthenticateData`.
  - The failure code is in `acknowledgment.acknowledgmentDetailList[].messageCode`.
  - `SMART_006` on `status` means the server no longer holds the login state. The site then
    reads `get-session-context` once and treats `isAuthorizedUser:true` with a
    `personalCode` as a finished login; otherwise the login failed.
  - The status enum also has `USER_CANCELLED`, `TIMEOUT`, `OTHER` and `SMART_1xx` codes.
    Which of them the QR flow returns in `smartIdAuthenticateData.status` was not seen:
    any value but `OUTSTANDING_TRANSACTION` and `USER_AUTHENTICATED` ends the login.
  - Not confirmed live yet; the owner's first login through the broker confirms it.
- Web2app (`…/smart-id/web2app/init|status`), Google and passkeys: out of scope; Google
  and WebAuthn are switched off on the web (RECON).

### Mobile-ID (code only, never tried)

`POST /egp_core/rest/authenticate/mob-id/` `{number, personalCode, application:"PATIENT",
uiModule:"DESKTOP", mode:"INIT"}`, then the same with `mode:"STATUS"` →
`mobileAuthenticateData`. Field names inside `mobileAuthenticateData`, the control code
field and the terminal states: **unknown** (O6).

### ID card (native local card, code only, never tried live)

O7 is closed by the portal's public page code (2026-12-28); no answer was seen live yet.

| Step | Request | Response |
| --- | --- | --- |
| challenge | `GET /egp_core/rest/authenticate/id-card/challenge` with the attempt's cookies | JSON field `nonce` (44 to 128 printable ASCII characters) |
| sign | the page's `web-eid.js` `authenticate(nonce)` | the same Web eID token (`web-eid:1.0`, ES384) as TARA, but the digest origin is the portal's own `https://eperearstikeskus.ee` |
| auth | `POST /egp_core/rest/authenticate/id-card/auth` `{"application":"PATIENT","uiModule":"DESKTOP","authToken":"<the token as a JSON STRING, not an object>"}` | HTTP 200 and `acknowledgment.responseCode == "ACC"` |

- `appServiceType` is undefined in the normal login and is not sent. The token is
  serialized with the shared `authn.WebEIDToken` JSON tags and carried as the string value
  of `authToken`.
- The submit requires exactly HTTP 200 with ACC; HTTP 201, ERR, REJ and any other refusal
  end the login without a context read. A bad or missing nonce ends before any signer
  call.
- The challenge and submit routes live under `/egp_core/rest/authenticate/id-card/` on the
  pinned portal origin, declared as portal routes by the direct binding and called through
  the runtime's JSON path. No TARA origin is involved.
- Local card login uses the same per-portal switch, helper, guards, lock and enrolment as
  every other card portal (task 051): self only, PIN1 only, no PIN/token/name/code/proof in
  logs, audit, errors, MCP answers or fixtures. The plugin holds no signing code; the core
  passes the nonce to `Runtime.CardProof` and the signer binds the proof to the portal
  origin from the service declaration, never from a portal answer.
- Tested against the local fake and the real core with a synthetic signer; the owner's
  live check with a real card follows.

### Session lifetime

- Front-end config: `sessionLength` 14400, `idleLength` 300, `messageFetchFrequency` 60
  (RECON). These are UI timers, not a measured server cap.
- Measured: login 12:06 on 2026-12-16, one `get-session-context` per minute kept it alive
  past 13:08 on 2026-12-17 (about 25 h, no hard cap seen).
- **Unknown:** the idle lifetime with no requests, and whether an expired session's
  context matches the anonymous one (O9). E21 keeps `Passive` with the local 4 min
  estimate (T3a); a keepalive or `Probe` policy needs O9 and is outside E21.
- `/logout` ends the session (HANDOFF).

## Session context and role matrix

`GET /egp_core/rest/get-session-context/` returns HTTP 200 for anonymous and
authenticated callers alike (measured). Key set (EVID, both cases): `activeRegister,
application, authSessionId, authenticationType, databaseTraceSessionFinal, employee,
enableRestrictUnderageUsers, googleAuthenticateData, gp, hasPaidService, isAuthorizedUser,
isUnderage, jSessionId, language, partnership, patientInstitution, patientRole,
personalCode, principal, register, representedInstitution, representerPerson, sessionId,
termsOutput, uImodule`.

- **Anonymous (measured):** `isAuthorizedUser` is **`null`**, not `false`, with
  `principal`, `representerPerson`, `gp`, `register`, `termsOutput`, `personalCode`
  null. RECON's "`isAuthorizedUser:false`" is superseded by EVID. Rule: only `true` is
  alive; `null` or `false` is not authenticated (expired); a missing key or a non-boolean
  non-null value is malformed. T3a's `TestAnonymous200` must use `null`.
- **Self (measured):** `isAuthorizedUser:true`, `application:"PATIENT"`,
  `uImodule:"DESKTOP"`, `authenticationType:"EE_SMART_ID"`, `patientRole:"EXTERNAL"`,
  `isUnderage:false`, `representedInstitution`, `patientInstitution`, `employee` null.
  `principal` and `representerPerson` have identical key sets (`id, personalCode,
  firstName, lastName, birthDate, genderCodeId, hasInsurance, insurance,
  patientRegisterList[], …`); the owner states they are the same person (HANDOFF: no role
  switching, `principal == representerPerson`). IDs are JSON numbers.
- **Self proof (frozen):** require `isAuthorizedUser === true` and
  `personalCode == principal.personalCode == representerPerson.personalCode ==` the
  verified subject, and `principal.id == representerPerson.id`, and
  `representedInstitution == null`. `principal.id` is the only person ID used in filters.
  Never compare against `gp.person.*`. `patientRole` meaning is unknown; record, do not
  gate on it. `patientRegisterList[]` is not used.
- **Representative / child:** never observed; the portal has no person switch (HANDOFF).
  Any context where the self proof fails, including `representerPerson` differing from
  `principal`, is refused with no data call. Ward messaging (`personWard`,
  `personWardId`) is out of scope. Children are reached only through "message to another
  doctor" below.
- **Terms:** `termsOutput{termsAccepted, acceptedTermsValid, validTermsId, …}`. The SPA
  makes no data calls until `termsAccepted` is `true` (code); the owner's is `true`
  (measured). A not-accepted context was never seen: `context.json` `terms_missing` is
  synthetic. `termsOutput` null on an authenticated context is treated as not accepted.
  Never call `/rest/general-request/accept-terms`.
- **Doctor fields (measured keys):** `gp{id, employeeCode, profession, speciality,
  person{id, firstName, lastName, personalCode, …}}`, `register{id, code, valid,
  validFrom, …}`. `doctor` projects gp ID, names, profession, speciality, register ID and
  code; never `gp.person.personalCode` or `employeeCode`. Whether `register.code` is an
  8-digit organizationRegCode and whether `employeeCode` matches Health's
  `practitionerCode`: **unknown** (O8). Their value formats are not in EVID.

## Error envelopes

| Case | HTTP | Body | Meaning |
| --- | --- | --- | --- |
| context, anonymous | 200 | context with `isAuthorizedUser:null` | not authenticated |
| general-request, no session | 403 | non-JSON (measured) | not authenticated |
| fetch accepted | 200 | `acknowledgment{responseCode:"ACC", acknowledgmentDetailList:null}`, `mode:"OK"` | success |
| fetch unscoped | 200 | `responseCode:"REJ"`, `acknowledgmentDetailList[{message, messageCode, personalCode, responseCode}]`, `mode:"FETCH"` | refusal (measured) |
| ERR | 200 | `responseCode:"ERR"` | refusal (code) |

- Success needs HTTP 2xx **and** `acknowledgment.responseCode == "ACC"`. Missing or other
  values on a read are malformed; on a mutation, unknown delivery.
- `acknowledgmentDetailList[].message` is portal text: never returned, logged or audited.
- Responses echo the request `filter` with server-added keys (`fieldName`, `tableName`,
  `high`, `low`, `isNull`, `joinTableKeys`, `nullsLast`, `exclude*`, `include`). Ignore
  the echo; validate only `acknowledgment`, `items`, `pagination`.

## Code tables

`POST /egp_core/rest/fetch-all-classificators/` with `["MESSAGE_TYPE","MESSAGE_DIRECTION",
"MESSAGE_STATUS"]` → `[{systemCode, classificatorCodes[{id, code, name, type,
classificatorSystemId, insertTime}]}]` (measured shape; IDs are numbers).

- Codes (HANDOFF): `MESSAGE_TYPE` QUESTION, LICENSE, PRESCRIPTION, MESSAGE, REGISTRATION,
  SICK_LEAVE, QUICK_QUESTION, FORWARD, OVERWEIGHT; `MESSAGE_DIRECTION` PATIENT_HCP,
  HCP_PATIENT, SYSTEM_HCP, SYSTEM_PATIENT, HCP_STANDBY, HCP_HCP; `MESSAGE_STATUS` NEW,
  IN_PROGRESS, COMPLETED. EVID holds a sample of the first two systems only.
- Load per operation from the current session, map by exact `code` string within the
  exact `systemCode`; require unique codes and IDs per system; never hardcode an ID or
  use `name` (localized). `fetch.json` has two sessions with different IDs.

## FETCH canonical form

`POST /egp_core/rest/general-request/`:

```
{"mode":"FETCH","application":"PATIENT",
 "filter":{"type":"filter",
   "element":[F("Message.directionCodeId",[<dir id>]),
              {"type":"and","element":[F(<person field>,["<principal.id>"]), …]},
              {"type":"sort","name":"Message.insertTime","order":"desc"}],
   "includeRelation":["masterMessage","attachmentList","sentByPerson","sentToPerson","typeCode","insertedBy"]},
 "pagination":{"limit":L,"offset":O}}
F(name, v) = {"type":"field","name":name,"value":v,"partial":null}   // values are strings
```

| Read | direction | `and` group |
| --- | --- | --- |
| inbound | HCP_PATIENT | `Message.sentToPersonId` |
| outbound | PATIENT_HCP | `Message.sentByPersonId` |
| inbox | HCP_PATIENT | `sentToPersonId`, `Message.threadTop=["true"]`, `Message.statusCodeId=[IN_PROGRESS]` |
| detail | — | `[F("Message.id",[id]), sort]`, same relations |

- Evidence: the measured ACC capture is a benign probe with exactly this nesting (one
  field, then an `and` group holding one field), no sort and no relations; it returned
  0 items. The full form with sort and the six relations is the site's (code, HANDOFF
  says ACC). A sort-only filter got REJ (measured). If production rejects the full form,
  that is a safe refusal; the T2 fake accepts only this form.
- No other mode, application, relation or field is ever sent. No DELETE.

## Messages (all fields **code**; the owner had 0 messages)

Fields the site reads: `id, subject, content, insertTime, messageSendTime,
directionCodeId, statusCodeId, typeCode.code, sentByPersonId, sentToPersonId,
sentByPerson{firstName,lastName}, masterMessageId, masterMessage, threadTop,
threadClosed, archived, registerId, crossCommunicationStatus, orderedServiceId,
attachmentsExist, attachmentList[], prescriptionStatusId, requiredTestId`.

- **Assumed in fixtures, unverified (O3):** IDs are JSON numbers (true for context and
  classificator IDs); times use `YYYY-MM-DDThh:mm:ss.sss+0000` (only the placeholder
  format in EVID); `typeCodeId` present; `threadTop` marks the newest message of a thread;
  shapes of `sentToPerson`, `masterMessage`, `insertedBy` relation objects.
- Attachment item fields: **unknown** (O11). Return `attachmentsExist` only, no names.
- Threads: a reply's `masterMessageId` is the root's ID; the root has none (code). Group
  by root; never return embedded relation objects or relation personal codes.
- Order: the server sorts each stream by `insertTime desc`; merge both streams, tie-break
  by ID descending; a tie on the latest message of one thread refuses reply.
- Status (code): inbound IN_PROGRESS is unread/open (the site's inbox filter);
  COMPLETED is what mark-as-read and reply-completion set; NEW semantics unknown. Return
  the code word, never the numeric ID.
- Special workflows (refuse reply): `requiredTestId` or `prescriptionStatusId` non-null,
  `threadClosed` or `archived` true, or a root type other than QUESTION or MESSAGE. The
  type allowlist is a SENIOR choice, widened only by T9 evidence: where the site keeps
  `requiresAsthmaTest` and which field marks a paid service are unknown (code names
  them, no field seen). `orderedServiceId` keeps the plan's T6a routing rules; the
  context's `hasPaidService` was `null` for the owner.

## Pagination

Response `pagination{count, limit, offset, totalCount, useCount}`; on the measured ACC
and REJ captures `count` and `totalCount` were `null` and `useCount` `false`. So the
portal gives no total by default. **Unknown (O4):** whether `useCount:true` yields a
total, the server's maximum `limit`, and whether a page shorter than `limit` always means
the end. Fixtures assume a short or empty page ends the stream (`thread.json`, limit 2).

## Writes (code; never exercised live)

New question, reply plus `SAVE_PARTIAL` completion, and cross-thread reply are as in
`docs/plan/E21-eperearstikeskus.md` and HANDOFF "Sending". Success is ACC plus
`items[0].id`. Mark-as-read is never exposed. The owner makes the first live send (T9).
Login, reading and sending have not yet been confirmed live.

### send_question (implemented, E21-T5)

`send_question({gp_id,register_id,subject,text})` is a separate `Write: true` tool bound
only to its named SAVE endpoint on `POST /egp_core/rest/general-request/`. It checks its
closed arguments before any request: `gp_id` and `register_id` are canonical positive
decimal strings copied from `doctor`, `subject` is nonblank valid UTF-8 up to 256 bytes,
and `text` is nonblank valid UTF-8 up to 8192 bytes. The subject, text and IDs are
preserved exactly.

`gp_id` and `register_id` are local guards only, never routing fields. The handler
re-reads the fresh verified self context in the same operation and refuses without any
SAVE when the current family doctor or practice registration differs, is missing, or the
session does not verify. It then fetches the code tables for this operation and resolves
the numeric `MESSAGE_TYPE` `QUESTION` id from the current session.

The one SAVE body is exactly
`{"mode":"SAVE","items":[{"type":"message","typeCodeId":<QUESTION>,"subject":<subject>,"content":<text>,"attachmentList":[]}]}`.
It omits `masterMessageId`, `sentToPersonId`, `registerId`, `personWardId` and every
other routing or extra field; the server routes the question to the current GP. The read
only code table POST is separate from the single SAVE POST.

Only HTTP 2xx with `acknowledgment.responseCode == "ACC"` and exactly one positive
integer `items[0].id` returns `service.Delivery{status: "sent", message_id: <id>}`.
`REJ` is the fixed `resource_denied` refusal and `ERR` is the fixed upstream failure.
A missing ID, malformed success, transport loss or other ambiguous answer is the fixed
`delivery_unknown` error ("delivery unknown, check the conversation before sending
again"); the SAVE is never repeated. Subject and text never enter audit, logs, errors or
the receipt. Login, reading and sending are not yet confirmed live; the owner sends the
first live question in person.

## Message to another doctor (owner path for the children)

- `GET /egp_core/rest/get-padi-institutions/` → `[{type:"institution", id, name}]`; public,
  no login; POST gives 403 (measured). Branches are separate institutions.
- `GET /egp_core/rest/general-request/institutions/{id}/employees` →
  `[{employeeId, firstName, lastName, profession, registerId, institutionId}]` (measured
  for two branches).
- Send: SAVE `{type:"message", typeCodeId:<QUESTION>, subject, content, attachmentList:[],
  sentToPersonId:<employeeId>, registerId:<employee.registerId>,
  crossCommunicationStatus:true}`; content at most 3000 characters (code). Subject is
  `"<et text of crossCommunication.other> - <title>"`; the Estonian text was not read
  (O10). No `isPremium` or `firstDoctorMessageInsertTime`.
- Cross replies: root `masterMessageId`, `crossCommunicationStatus:true`, target
  `registerId`, `sentToPersonId` omitted without `orderedServiceId`, no completion of the
  previous message (code). Cross rows come back in the ordinary two fetches.
- Whether a doctor outside the patient's list may refuse: unknown; report the receipt
  only.

## Platform scope

- Only the active patient platform of the login. `/rest/switch-patient-platform/` exists
  (one login, several family-doctor platforms of the same person); never called.
- The empty lists may mean "no conversations" or "conversations on another platform"
  (O5). Report empty ACC as empty on this platform only.
- Claims for T3c: host `eperearstikeskus.ee` only. `Codes` and `PracticeRegCodes` stay
  empty.

## Perekliinik (advisory only)

The owner found "Perekliinik OÜ" at Pelgulinna and Kiili in the public institutions list
(HANDOFF, plan Additions). A name with two branches identifies no patient, registration
or route. No organizationRegCode has been independently verified, so none is claimed
(O8).

## Status per method and tool

| Item | Status | Evidence / gate |
| --- | --- | --- |
| Smart-ID QR login | evidenced; status body from the site's code | owner login; O1 closed by code |
| Mobile-ID login | blocked | O6 → T7 |
| ID card login | code; local fake and core tests with a synthetic signer; not confirmed live | O7 closed by code; live check follows |
| `doctor` | evidenced (context keys) | EVID self; needs T3a login |
| `conversations` (list) | empty ACC evidenced; items synthetic-only | O3 |
| `conversation` (thread) | synthetic-only; completeness blocked | O3, O4 |
| `send_question` | implemented, synthetic-only; login, reading and sending not yet confirmed live | T9 (owner first live send) |
| `reply` | synthetic-only; blocked behind thread completeness | O4 via T4b; T9 |
| `institutions`, `doctors` | evidenced (live reads) | — |
| `message_other_doctor` | synthetic-only; subject blocked | O10 |

## Open items

| ID | Missing fact | Gates |
| --- | --- | --- |
| O1 | Closed by the site's code on 2026-12-28 (see Login); the first live login confirms it | — |
| O2 | Closed by the 2026-12-29 live measurement (see Transport): `JSESSIONID` on `/egp_core` HttpOnly without Secure, `AWSALB` on `/` seven days without Secure, `AWSALBCORS` not needed | — |
| O3 | Real message item shape (types, time format, `threadTop`, relations) | T9; T4a/T4b stay synthetic until then |
| O4 | Pagination totals, max limit, end-of-stream rule | T4b completeness claim, hence T6a, T6b |
| O5 | Conversations on another platform? | T9 only |
| O6 | Mobile-ID response and control-code fields | T7 |
| O7 | Closed by the site's public code on 2026-12-28 (see Login); live check follows | — |
| O8 | `register.code`/`employeeCode` vs Health IDs; Perekliinik organizationRegCode | T3d live matching; T3c PracticeRegCodes (stay empty) |
| O9 | Idle lifetime without requests; expired context shape | no E21 row (future keepalive policy) |
| O10 | Estonian `crossCommunication.other` subject text | T-x2 |
| O11 | Attachment item fields | attachment names in T4b (omitted until then) |

O10 needs one read of the public bundle's et translation. It sends no message.

## Fixtures (`testdata/`, synthetic)

`qr.json` (init, refresh, pending, authenticated, refused, timeout, failure);
`context.json` (anonymous with null flag, self, representative, terms_missing,
malformed_missing_flag); `fetch.json` (two classificator sessions, four canonical
requests, anonymous 403, accepted empty, rejected unscoped); `thread.json` (inbound 3
pages and outbound 2 pages at limit 2, one detail, expected grouping incl. a refused
special workflow).

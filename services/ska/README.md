# Sotsiaalkindlustusamet portal plugin

**Lets an AI assistant read Sotsiaalkindlustusamet (SKA) self-service data,
preview and send one client inquiry, and preview and plan one child leave period
for the logged-in person (`iseteenindus.sotsiaalkindlustusamet.ee`).**

This is a plugin of [tara-broker](../../README.md). The core logs the person in
and keeps the session; this plugin knows where the data is and returns it under
English snake_case names.

## What an assistant can do

| Tool | What it returns |
| --- | --- |
| `whoami` | the personal code (without the `EE` prefix) and name of the person logged in |
| `benefits` | the benefits list, including children under `subject_persons`; with an `id`, one benefit with its decisions and masked payout account; measured optional fields are left out when the portal omits them |
| `payments` | family benefit payments in pages, newest first; with a payout notice UUID `id`, how one payment was calculated, with tax, payout channel (account masked) and monthly totals |
| `leave_days` | allowance planning (type-specific plan fields) and paternity leave (dates in ISO form) in one answer; a failed part is named in `failed_sections` |
| `pension` | seniority total, pension date and funded pension visibility with the number of payments |
| `applications` | disability qualifications, maintenance eligibility, and counts of disability, pension and maintenance allowance applications in separate sections; a failed section is named in `failed_sections` |
| `inbox` | client inquiry subjects, dates and read flags, plus only the total counts of incoming and other documents |
| `send_inquiry` | choices for a new inquiry; a preview and, with confirmation, one new inquiry or reply to an inbox entry |
| `plan_child_leave` | choices for the payout account and employers; a preview and, with confirmation, one `CHILD_LEAVE` (child leave) period for the logged-in person |

### Sending an inquiry

`send_inquiry` is a confirmed write tool under the existing write grant. With
neither a subject nor a reply target it returns the subjects and domains from
the choices list and issues no confirmation id. A new inquiry takes `text` and
either `subject_id` from the list or a free `subject` of up to 100 characters
with a `domain` from the list; a supplied domain must belong to the chosen
subject. A reply takes `text` and `reply_to_id` from the chosen `inbox` page
(`page`, default the first), with no subject. Mixed inputs are refused.

A call without `confirm: true` and the issued `confirmation_id` sends nothing
and returns the full text, chosen subject or inbox entry in a plain preview.
The confirmation id is one-time, lives in broker memory only, and an unchanged
state is required. The write is sent once as multipart JSON (part `message` or
`reply`) and a 2xx answer is reported as accepted with no invented fields. A
5xx or lost answer is `delivery_unknown` and is never repeated. Audit records
only the fixed action words `preview`, `inquiry` and `reply`, never the text, a
code or an id.

The portal's text limit was not measured; no separate text cap is added. The
broker's 64 KiB encoded request body limit applies (JSON escaping included),
and the preview answer with the full text must fit the broker's result limit.
Text is never shortened.

### Planning child leave

`plan_child_leave` is a confirmed write tool under the existing write grant.
It plans one period of allowance type `CHILD_LEAVE` (lapsepuhkus) per call and
only for the logged-in person. Withdrawal is not offered because the portal's
revoke route for `CHILD_LEAVE` has not been proven.

The child id comes from `child.id` of a current `CHILD_LEAVE` entry in
`leave_days`; it is checked in the dashboard planning answer before any
child-specific request. `customerPlanningAllowed` must be `true` in that answer
on both the preview read and the confirming read. The requested period must lie
in `allowedPlanningRange` and contain no date from `disabledDates`.

The account lists only suffixes (their last four characters) in choices and in
the preview. With one account and no `account_suffix`, that account is used; a
given suffix must match exactly one current account, and no account or no match
is refused. The full chosen account is bound only in the private preview state
and in the request body; it never appears in a result, audit, log or error.

Employers are optional. `employers` must be stated: an omitted list returns a
selection response with employer names and registry codes and issues no
confirmation id. An explicitly empty list means `employers: []` and no message.
For named employers the caller supplies `{registry_code, email}`; the email
address must come from the owner. The tool never adds an employer, never
guesses or replaces an address and never silently drops a named employer. Every
named registry code must be in the portal's own employer list read in the same
call; an unknown or duplicate code, or an unreadable list with a named
employer, refuses the whole request. If the portal's employer list cannot be
read, only a plan without a message is possible, and the preview says so. The
preview shows every actual recipient with its full address, the dates, the
inclusive number of days and the last four characters of the account. Addresses
are personal data and never enter audit, logs or errors.

A call without a confirmation id changes nothing. Sending needs `confirm: true`,
the valid one-time `confirmation_id` and the same arguments; any change to the
planning limits, the child entry, the chosen account or the employers in the
confirmation state refuses without sending. The request is sent once as JSON
`POST /auth/gateway/parental-benefit/portal/api/allowances` with `period`,
`allowanceType`, `receiverIban`, `subjectId` and `employers`. For the logged-in
person the `receiverId` key is left out of the body and the `receiverId` query
argument out of every GET; the POST omission is an assumption taken from the
page code and confirmed at the first live plan. The `userId` and customer id
are never sent. Any 2xx is reported as accepted with no invented fields; a 5xx
or lost answer is `delivery_unknown` and is never repeated. Audit records only
the fixed action words `preview` and `plan`, never a code, an id, an account or
an address.

## What it never touches

- Only two write tools are declared: `send_inquiry` with its two named write
  endpoints (`POST /client-inquiry/portal/api/inbox/new` and
  `POST /client-inquiry/portal/api/inbox/{id}/reply`) and `plan_child_leave`
  with its single named write endpoint
  (`POST /auth/gateway/parental-benefit/portal/api/allowances`). No files,
  attachments, employer creation, withdrawal or other writes are declared or
  prepared.
- Decision files, documents and combined offerings are never opened; their ids
  and names are only listed where the benefit detail carries them.
- Inquiry text and document contents or entries are never opened; opening them
  may count as received. The inbox reports only inquiry summaries and the total
  counts of the two document lists. A reply is checked only against the inbox
  page read in the same call and never opens the inquiry body. Document titles
  are not supported yet because no document element has been seen.
- Maintenance allowance debtors are left out: they are data of other people,
  not an application.
- The read tools return an allowlist of named typed fields only. Unlisted
  fields and keys never pass at any depth. `subjects` is left out because its
  shape has not been measured.
- Arrays whose element shape has not been seen (the application lists, the
  funded pension payment list, alimony reports, and both qualification message
  lists) return only their counts, never their entries.
- Returned free text (subjects, child names, type words, codes and ids) goes
  through the link filter only: whitespace-delimited link-shaped words
  (containing `://`, a leading `/` after punctuation, or `=` after `?`, `#`,
  `&` or `;`) are replaced by `[link]`. Text otherwise goes through as the
  portal wrote it, including amounts and account numbers (owner decision).
  Amounts and dates are checked as typed fields and never go through the
  text filter.
- Acting for another person is not supported: the plugin never sends the
  `Represented-Id` header.
- Full bank account numbers are also masked in `payout_info` and
  `payout_channel`. `plan_child_leave` returns only the last four characters in
  choices and previews; the full chosen account stays in the private state and
  the request body only.
- `SESSION` is required and `XSRF-TOKEN` is optional; both are persisted on the
  portal host at path `/` under the strict Secure rule. Only a named write
  sends `X-XSRF-TOKEN` from `XSRF-TOKEN`; login, reads and renewal work without
  it, and a write without it is refused with "log in again" without dropping
  the session. Saved sessions without the optional cookie are kept as they are.

## State

Works, as a plugin behind the [plugin contract](../../docs/service-contract.md).

## What is known about the portal (measured 2026-12-28 and 2026-12-29, GET only)

- Login starts at `GET /auth/login` and passes through GovSSO to the usual TARA
  page. No extra hosts are needed.
- After login the portal sets `SESSION` (path `/`) and `XSRF-TOKEN` (path `/`).
  Both are persisted at `/` on the portal host under the strict Secure rule;
  `SESSION` is required and `XSRF-TOKEN` is optional. A named write sends
  `X-XSRF-TOKEN` from `XSRF-TOKEN`; reads and renewal never send that header.
- `GET /auth/session/userinfo` answers the logged-in person's data
  (`name`, `personalCode`, `representations`, `sessionExpiry` in milliseconds,
  and other fields). It does not extend the session. Without a session it
  answers 401.
- `GET /auth/session/userinfo?userActive=true` extends the session to 10
  minutes from now. The plugin uses it for Renew maintenance before the
  10-minute expiry runs out; the expiry comes from `sessionExpiry`.
- Every data path starts with `/auth/gateway`; without it the portal answers
  401 with HTML.
- `GET /auth/gateway/benefit/portal/api/benefits` lists benefits and
  `GET /auth/gateway/benefit/portal/api/benefits/{uuid}` adds decisions, payout
  info and combined offerings. Benefit status words stay unchanged:
  `MAARATUD` granted, `PEATATUD` suspended, `LOPETATUD` ended. Measured on
  2026-12-29: `statusFrom` may be missing; on the detail `decisions` and
  `payoutInfo` may be missing, and inside `payoutInfo` `bank` and `value` may
  be missing. A missing field is left out of the result.
- `GET /auth/gateway/parental-benefit/portal/api/payout-notice/all?page&size&sort=payoutDate,desc`
  lists family benefit payout notices in pages; `sort` is required. A payout
  notice `id` is a canonical hyphenated UUID string in the list and detail;
  `GET /auth/gateway/parental-benefit/portal/api/payout-notice/{id}` takes
  that UUID and returns the calculation details.
- `GET /auth/gateway/dashboard/portal/api/allowance-planning` returns
  `{customerPlanningAllowed, allowancePlans:[…]}`. Measured on 2026-12-29, the
  plan fields depend on `type`: `CHILD_LEAVE` has `child {id, name}`,
  `unusedDays` and `lastPlannableDate`; `CHILD_ALLOWANCE` and
  `ALLOWANCE_FOR_FAMILIES_WITH_MANY_CHILDREN` have `monthlyAmount`,
  `monthlyRate` and `period {startOn, endOn}`. An unknown plan type returns the
  listed fields that are present.
  `GET /auth/gateway/familyallowance/portal/api/paternity-leave` returns
  `{births:[…]}`; its `dateOfBirth` is `dd.mm.yyyy` and is returned as
  `YYYY-MM-DD`. Allowance type words stay unchanged, for example `CHILD_LEAVE`
  (child leave) and `CHILD_ALLOWANCE` (child allowance).
- `GET /auth/gateway/pension-seniority/portal/api/qualifying-periods/seniority-total`
  returns `{years, months, days}`;
  `GET /auth/gateway/pension-application/portal/api/applicant/pension-data`
  returns `{pensionDate, pensionGranted}`;
  `GET /auth/gateway/funded-pension-payments/portal/api/benefit/visibility`
  answers a bare bool and `…/benefit/list` an array whose element was not
  measured, so only its entry count is returned.
- `GET /auth/gateway/disability-application/portal/api/applications` and
  `GET /auth/gateway/pension-application/portal/api/applications` are arrays
  whose elements were not measured, so only their entry counts are returned.
  Disability qualifications come from
  `GET /auth/gateway/disability-application/portal/api/qualifications`
  (`{messages, qualifications:[{applicationCode, applicationSystemSource,
  messages, validUntil}]}`); both message arrays were not measured and only
  their counts are returned.
- `GET /auth/gateway/maintenance-allowance/portal/api/alimony-reports` is an
  array whose elements were not measured, so only its entry count is returned;
  `GET /auth/gateway/maintenance-allowance/portal/api/alimony-reports/eligibility`
  returns `{eligible}`. The debtors route is not declared.
- `GET /auth/gateway/client-inquiry/portal/api/inbox?page&size` returns
  `{unreadCount, items:[{id, subject, receivedAt, read}]}`.
  Seen live: `id` is a UUID and `receivedAt` is `dd.mm.yyyy hh:mm` without a zone;
  the tool returns it as `yyyy-mm-ddThh:mm`.
- `GET /auth/gateway/client-inquiry/portal/api/message-subjects` returns
  `[{id, domain, name:{et,en,ru}, description:{et,en,ru}}]`; measured on
  2026-12-29, `description` is missing from some subjects. A missing
  description is left out of the choices; when present it must have all three
  keys. The plugin returns these subjects and their distinct domains as the
  choices for a new inquiry.
- From the pages' code only, not sent live: `POST
  /auth/gateway/client-inquiry/portal/api/inbox/new` takes multipart part
  `message` with JSON `{content, domain, subjectId, subject}` (exactly one of
  `subjectId` and `subject` is null), and `POST
  /auth/gateway/client-inquiry/portal/api/inbox/{id}/reply` takes multipart part
  `reply` with JSON `{content}`. No file parts exist. Any 2xx is accepted as
  accepted by the portal and no response fields are read; the answers to these
  writes were never seen live.
- Allowance planning paths under
  `/auth/gateway/parental-benefit/portal/api/allowances`:
  `GET /child-leave-allowance-plan-meta-info?subjectId=<child id>` (measured)
  returns `{allowedPlanningRange:{startOn,endOn}, disabledDates, eligibilityEndDate,
  plannedDays, unplannedDays, subjectFullName}`); `GET /allowance-creation-bank-accounts`
  (measured) returns an array of account number strings; `GET
  /allowance-creation-employers` takes only the optional query `receiverId` and
  returns an array whose page uses `registryCode` and `name`. The employer list
  answered 400 with HTML both without the argument and with the person's own
  `userId`, so no employer element was seen live. For the logged-in person
  `receiverId` is left out of every GET and of the POST body (`userId` and a
  customer id are never sent); the POST omission is an assumption to confirm at
  the first live plan.
- From the pages' code only, not sent live: `POST
  /auth/gateway/parental-benefit/portal/api/allowances` takes JSON
  `{period:{startOn,endOn}, allowanceType:"CHILD_LEAVE", receiverId, receiverIban,
  subjectId, employers:[{registryCode, name, email}]}`, with `receiverId` left
  out for the logged-in person. The page reads `status`; the answer to this
  write was never seen live, so any 2xx is accepted as accepted and no response
  fields are read. The board writes to the named employers.
- `GET /auth/gateway/document-management/portal/api/documents/incoming` and
  `…/documents/other` (`?page&size`) return pages `{content, totalElements, …}`;
  no element was seen, so the plugin reads only `totalElements` and never
  returns an item.
- The plain `userinfo` request is the session check. Every answer must be JSON:
  an unknown path or a bad request may answer 200 with `text/html`, which the
  plugin refuses as an unreadable answer.
- Errors never repeat a portal response body.

The tests are synthetic: `MARI MAASIKAS`, `48001010001`, invented employer
addresses and account numbers, and a local fake on exact origins. No live
traffic was recorded in the repository.

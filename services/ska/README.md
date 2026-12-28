# Sotsiaalkindlustusamet portal plugin

**Lets an AI assistant read Sotsiaalkindlustusamet (SKA) self-service data for the logged-in person (`iseteenindus.sotsiaalkindlustusamet.ee`).**

This is a plugin of [tara-broker](../../README.md). The core logs the person in
and keeps the session; this plugin knows where the data is and returns it under
English snake_case names.

## What an assistant can read

| Tool | What it returns |
| --- | --- |
| `whoami` | the personal code (without the `EE` prefix) and name of the person logged in |
| `benefits` | the benefits list, including children under `subject_persons`; with an `id`, one benefit with its decisions and masked payout account |
| `payments` | family benefit payments in pages, newest first; with an `id`, how one payment was calculated, with tax, payout channel (account masked) and monthly totals |
| `leave_days` | allowance planning (days left, last date to plan) and paternity leave in one answer; a failed part is named in `failed_sections` |
| `pension` | seniority total, pension date and funded pension visibility with the number of payments |
| `applications` | disability qualifications, maintenance eligibility, and counts of disability, pension and maintenance allowance applications in separate sections; a failed section is named in `failed_sections` |
| `inbox` | client inquiry subjects, dates and read flags, plus only the total counts of incoming and other documents |

## What it never touches

- Writes are not declared and not prepared. Only GET endpoints for the session
  and reads are declared.
- Decision files, documents and combined offerings are never opened; their ids
  and names are only listed where the benefit detail carries them.
- Inquiry text and document contents or entries are never opened; opening them
  may count as received. The inbox reports only inquiry summaries and the total
  counts of the two document lists. Document titles are not supported yet
  because no document element has been seen.
- Maintenance allowance debtors are left out: they are data of other people,
  not an application.
- The four tools return an allowlist of named typed fields only. Unlisted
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
  `payout_channel`.
- `XSRF-TOKEN` is not persisted; only the required `SESSION` cookie is.

## State

Works, as a plugin behind the [plugin contract](../../docs/service-contract.md).

## What is known about the portal (measured 2026-12-28, GET only)

- Login starts at `GET /auth/login` and passes through GovSSO to the usual TARA
  page. No extra hosts are needed.
- After login the portal sets `SESSION` (path `/`) and `XSRF-TOKEN` (path `/`).
  Only `SESSION` is persisted, required, at `/` on the portal host under the
  strict Secure rule.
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
  `MAARATUD` granted, `PEATATUD` suspended, `LOPETATUD` ended.
- `GET /auth/gateway/parental-benefit/portal/api/payout-notice/all?page&size&sort=payoutDate,desc`
  lists family benefit payout notices in pages; `sort` is required.
  `GET /auth/gateway/parental-benefit/portal/api/payout-notice/{id}` returns
  the calculation details.
- `GET /auth/gateway/dashboard/portal/api/allowance-planning` returns
  `{customerPlanningAllowed, allowancePlans:[…]}` for leave days and the last
  planning date. `GET /auth/gateway/familyallowance/portal/api/paternity-leave`
  returns `{births:[…]}`. Allowance type words stay unchanged, for example
  `CHILD_LEAVE` (child leave) and `CHILD_ALLOWANCE` (child allowance).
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
- `GET /auth/gateway/document-management/portal/api/documents/incoming` and
  `…/documents/other` (`?page&size`) return pages `{content, totalElements, …}`;
  no element was seen, so the plugin reads only `totalElements` and never
  returns an item.
- The plain `userinfo` request is the session check. Every answer must be JSON:
  an unknown path or a bad request may answer 200 with `text/html`, which the
  plugin refuses as an unreadable answer.
- Errors never repeat a portal response body.

The tests are synthetic: `MARI MAASIKAS`, `48001010001`, and a local fake on
exact origins. No live traffic was recorded in the repository.

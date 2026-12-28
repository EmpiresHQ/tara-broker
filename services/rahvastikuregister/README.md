# Rahvastikuregister portal plugin

**Lets an AI assistant read Rahvastikuregister (the Estonian population register, `www.rahvastikuregister.ee`) for the logged-in person and the children in their care.**

This is a plugin of [tara-broker](../../README.md). The core logs the person in
and keeps the session; this plugin knows where the register's data is and
returns it in a short, useful form. It only reads.

## What is known about the portal (measured 2026-12-28, GET only)

- Login starts at `GET /oauth2/authorization/oidc?ui_locales=et` and passes
  through GovSSO to the usual TARA page. The final landing is `/auth?TabId=…`.
  The `TabId` value is a session secret kept by the core and sent on every
  request to the portal in the header `tabId`, together with the constant
  header `currentLanguage: et`. Without it the portal answers 401 and the
  renewal answers 200 `false`.
- The session cookie is `__Host-sessionHandle` at `/` on the portal host only.
- `GET /api/account` answers the logged-in person's `code` (without `EE`),
  `id` (with `EE`), `login`, `firstName`, `lastName` and `authorities`. It
  proves the session and answers 401 without one.
- `POST /jwt/applyrefreshtoken` with an empty body renews the session. Only the
  body `true` is a success; `false` with 200 means the session is gone. The
  session is renewed every 8 minutes and the saved renewal time is the baseline
  for the next deadline; an account probe never advances it. A daemon restart
  renews at once.
- With the role `ROLE_DATAUPDATEREQUIRED` the register answers 403 to nearly
  everything. Login and `whoami` still work; every other tool answers with a
  fixed message asking the person to check and save their data on
  https://www.rahvastikuregister.ee and log in again. The broker never saves the
  data itself.
- `GET /api/personaldata/applicant-people` answers the people related to the
  logged-in person: rows with `code`, `firstName`, `lastName`, `fullName`,
  `role` and `valid`. The roles are `R0` self, `R1` mother, `R2` father,
  `R4` child, `R5` ward and `R6` guardian.
- `GET /api/personaldata/data/{code}` answers one person's record. It is about
  400 KB and takes about 8 seconds, most of it the top-level `classifiers`
  array. The core's limits (8 MiB and 30 seconds per request) already allow
  it; this plugin raises no limit. The `contactStatDTO` object holds contact
  data and is dropped too.
- `GET /api/property/all` answers the owner's properties with their residents
  and a `residentsListPdf` field. The PDF field is dropped.
- `GET /api/application/all` answers the applications, those waiting for the
  person's consent, and document applications. The portal takes 6 to 22 s; the
  request timeout is 30 s. One request per call, no parallel requests.
- `GET /api/notifications/get?page&pageSize&filter` answers `{total,
  teavitamised:[{id, kuupaev, nagemiseKuupaev, pealkiri, sisu, teavitusId}]}`.
  Pages start at 1; the filter `OnNagemata()` gives only unread notices.
  Reading does not mark a notice as read and this plugin never sends the mark
  request.
- `GET /api/access-restriction/all` answers `advertPersonRestrictions` and
  `researchPersonRestrictions`, each with `type`, `language`,
  `restrictionsWithChanges` and `restrictions`. `language`, `startDate` and
  `endDate` were only seen null; the format of `startDate` and `endDate` was not
  measured, so a non-null value passes through unchanged. `currentDate` is a
  datetime without a zone.
- `GET /api/data-tracker` answers `{usageList:[{logTime, receiver, action}]}`.

## Tools

- `whoami`: the logged-in person's personal code and name. It still works
  when the register requires a data check.
- `person`: one person's record with main data, current address, address
  history, documents with their end dates and family. It returns only the
  measured fields in snake_case, leaves out `classifiers` and
  `contactStatDTO`, and masks or drops sensitive content inside the
  unmeasured pass-through fields. Without an argument it reads the logged-in
  person. `personal_code` selects a child only after the plugin checks the
  code locally, reads `/api/account` once, reads `applicant-people` in the same
  call and finds exactly one row with that code, role `R4` and `valid` true.
  Any other code is refused before `/api/personaldata/data/{code}` is
  requested. A grant to the owner includes the owner's children; there is no
  separate grant per child.
- `properties`: the owner's properties and the people registered at each
  address, with `residentsListPdf` left out.
- `applications`: the person's applications, each with its listed fields in
  snake_case, `applicantContact` left out and known status codes shown as
  words: `1` on hold, `2` incomplete, `3` signing, `5` cancelled, `6` in
  review, `7` finished, `8` returned; an unknown status passes through
  unchanged. `applicationType` codes stay unchanged: `A01` residence
  registration, `A02` residence termination, `A04` certificate, `A05` birth,
  `A06` name, `A10` marriage, `A11` extract, `A12` divorce, `A14` name change.
  `applicationsWaitingForApproval` and `documentApplications` were only seen
  empty; nonempty elements are returned under `applications_waiting_for_approval`
  and `document_applications` in `{not_described: true, items: [...]}`, cleaned
  recursively with account numbers masked and file contents and links dropped.
  It makes exactly one `/api/application/all` request and no detail or file
  request.
- `notices`: paged notices with `page`, `page_size` (default 20, 1 to 100) and
  `only_unread` (default false). The result carries `items` with `id`, `date`,
  `read_date`, `title`, `text` and `notice_id`, plus `total`, `page`,
  `page_size` and `has_next`. It sends only the one GET read, with the portal's
  `page`, `pageSize` and `filter` query values, and never marks anything read.
- `data_use`: who looked at the data in this register, newest first, with
  `time`, `receiver` and `action`, plus the full `total`. `limit` is 1 to 1000
  (default 200), like eesti's `data_use`.
- `restrictions`: bans on using the data for advertising and research. Both
  branches are returned as `advert_person_restrictions` and
  `research_person_restrictions`, each with only `type` and `restrictions`;
  `language`, `restrictionsWithChanges` and `currentDate` are left out. Each
  restriction has `code`, `first_name`, `last_name`, `start_date`, `end_date`,
  `unlimited` and `valid`; `start_date` and `end_date` pass through unchanged
  when non-null. The list includes the logged-in person and the children in
  their care, by the owner's decision for this portal.
- Every read is GET only. With `ROLE_DATAUPDATEREQUIRED`, every tool except
  `whoami` answers with the fixed message asking the person to check and save
  their data on https://www.rahvastikuregister.ee and log in again here.
- An answer over the tool result limit is never silently cut for `person` and
  `properties`: `left_out` names every omitted field or count. A malformed
  required part is a clear `unreadable person`, `unreadable properties`,
  `unreadable applications`, `unreadable notices`, `unreadable data use` or
  `unreadable restrictions` error, never a partial result. Errors never carry
  a portal body and notice text never appears in logs, audit or errors.
- The recursive pass-through cleaner drops wrapped base64 only when it is a
  long unbroken run or short encoded chunks separated by line breaks, so an
  ordinary warning such as "Registered residence information unavailable" is
  kept.

The tests are synthetic: `MARI MAASIKAS`, `48001010001`, and a local fake on
exact origins. No live traffic was recorded in the repository.

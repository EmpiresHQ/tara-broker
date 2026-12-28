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
  `role` and `valid`. The roles are `R0` self, `R1` mother, `R2` father, `R4`
  child, `R5` ward and `R6` guardian.
- `GET /api/personaldata/data/{code}` answers one person's record. It is about
  400 KB and takes about 8 seconds, most of it the top-level `classifiers`
  array. The core's limits (8 MiB and 30 seconds per request) already allow
  it; this plugin raises no limit. The `contactStatDTO` object holds contact
  data and is dropped too.
- `GET /api/property/all` answers the owner's properties with their residents
  and a `residentsListPdf` field. The PDF field is dropped.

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
- Every read is GET only. With `ROLE_DATAUPDATEREQUIRED`, `person` and
  `properties` answer with the fixed message asking the person to check and
  save their data on https://www.rahvastikuregister.ee and log in again here.
- An answer over the tool result limit is never silently cut: `left_out`
  names every omitted field or count. A malformed required part is a clear
  `unreadable person` or `unreadable properties` error, never a partial result.

The tests are synthetic: `MARI MAASIKAS`, `48001010001`, and a local fake on
exact origins. No live traffic was recorded in the repository.

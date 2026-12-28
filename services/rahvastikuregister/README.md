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
- The service name is `rahvastikuregister` and its one tool for now is
  `whoami`: the logged-in person's personal code and name.

The tests are synthetic: `MARI MAASIKAS`, `48001010001`, and a local fake on
exact origins. No live traffic was recorded in the repository.

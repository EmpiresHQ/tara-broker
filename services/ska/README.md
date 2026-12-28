# Sotsiaalkindlustusamet portal plugin

**Lets an AI assistant read Sotsiaalkindlustusamet (SKA) self-service data for the logged-in person (`iseteenindus.sotsiaalkindlustusamet.ee`).**

This is a plugin of [tara-broker](../../README.md). The core logs the person in
and keeps the session; this plugin knows where the data is and returns it under
English snake_case names. This first part provides login, the session and
`whoami`; the read tools follow in separate tasks.

## What an assistant can read

| Tool | What it returns |
| --- | --- |
| `whoami` | the personal code (without the `EE` prefix) and name of the person logged in |

## What it never touches

- Writes are not declared and not prepared. Only GET endpoints for the session
  are declared.
- Acting for another person is not supported: the plugin never sends the
  `Represented-Id` header.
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
- The plain `userinfo` request is the session check. Every answer must be JSON:
  an unknown path or a bad request may answer 200 with `text/html`, which the
  plugin refuses as an unreadable answer.
- Errors never repeat a portal response body.

The tests are synthetic: `MARI MAASIKAS`, `48001010001`, and a local fake on
exact origins. No live traffic was recorded in the repository.

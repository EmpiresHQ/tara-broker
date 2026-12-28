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

## What it never touches

- Writes are not declared and not prepared. Only GET endpoints for the session
  and reads are declared.
- Decision files, documents and combined offerings are never opened; their ids
  and names are only listed where the benefit detail carries them.
- Acting for another person is not supported: the plugin never sends the
  `Represented-Id` header.
- Full bank account numbers are masked in `payout_info` and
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
- The plain `userinfo` request is the session check. Every answer must be JSON:
  an unknown path or a bad request may answer 200 with `text/html`, which the
  plugin refuses as an unreadable answer.
- Errors never repeat a portal response body.

The tests are synthetic: `MARI MAASIKAS`, `48001010001`, and a local fake on
exact origins. No live traffic was recorded in the repository.

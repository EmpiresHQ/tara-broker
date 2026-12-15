# eesti.ee portal plugin

**Lets an AI assistant read what the Estonian state portal knows about a person (`www.eesti.ee`): who asked for their data in the state registers, and the blocks of the personal page (population register, documents, vehicles, real estate, health insurance, tax debt).**

This is a plugin of [tara-broker](../../README.md). The core logs the person in and keeps the session; this plugin knows where things are on eesti.ee and returns them in a short, useful form. It only reads, and only for the person who logged in.

```mermaid
flowchart LR
    ai["AI assistant"] -- "documents?" --> core["tara-broker core"]
    core -- "your session" --> plugin["eesti plugin"]
    plugin -- "reads through eesti.ee's own proxies" --> portal["eesti.ee"]
    plugin -- "short answer" --> ai
```

## What an assistant can read

These are the tools this plugin exports. An assistant gets them from `describe_service eesti` and runs one with `call` (see [Three commands](../../docs/how-it-works.md#three-commands-however-many-portals)).

| Tool | What it returns |
| --- | --- |
| `whoami` | the personal code (without the `EE` prefix) and name of the person logged in |
| `registers` | the state registers Andmejälgija knows about and whether each answers |
| `data_use` | who asked for the person's data in the state registers, newest first, with an optional period, register list, receiver filter and limit |
| `person` | population register data: names, personal code, address, birth date, citizenship, contacts, children |
| `documents` | identity documents and driving licences, with `expires_in_days` |
| `vehicles` | vehicles in the traffic register, including stolen and transfer flags |
| `real_estate` | properties in the land register with their cadastres and links |
| `health_insurance` | family doctor, European health insurance card, dental and prosthetics benefits, payout account, health certificates, work ability |
| `notary` | notarial transactions (the portal's array unchanged) |
| `sick_leave` | sick leave certificates for a period (default: the last 365 days) |
| `tax_debt` | whether the Tax and Customs Board records a tax debt on a date |

Tools return the portal's fields under English snake_case names, values unchanged; a missing or null field is left out. Every tool of the personal page first reads `userinfo`, and if the portal session represents a company instead of the person it refuses with `bad_request` and reads nothing else.

## Only the person

The plugin does not implement `tara.IdentityService`: it lists no companies and switches no identity. Only the person who logged in is read. `Actor.ID` is the personal code without the `EE` prefix, so it matches the health plugin. A session that still represents a company on the portal (switched in a browser) is refused by every tool.

## What it never touches

- No company routes and no company operations (owner, 2026-12-15). The company routes measured below are kept for a later task.
- The mailbox (`/bff-api/pk2-eestiee/v1/…`) did not answer (503/504) and is left out.
- The Police photo, prescriptions, life events, the calendar of dates, agriculture counts, empty obligation routes and rolebinding statistics are left out.
- Nothing is ever submitted or changed. The only state-changing endpoint is `extend`, the session refresh.

## State

Works, as a plugin behind the [plugin contract](../../docs/service-contract.md). Plan: [E12](../../docs/plan/E12-eesti.md).

## What is known about the portal (measured 2026-12-15, not guessed)

All requests carry the session cookies to `www.eesti.ee` and nowhere else. The core sets `Accept-Language`; the plugin sends no `Accept-Language` of its own. Andmejälgija requests carry a fresh `X-Correlation-Id` UUID (version 4 from `crypto/rand`) as well.

**Login.** `GET /timur/oauth2/authorization/govsso` (no query; a `callback_url` makes the portal answer 400) → `govsso.ria.ee/oauth2/auth` → `govsso.ria.ee/login/init` → `tara.ria.ee/oidc/authorize` → TARA → … → `govsso.ria.ee/login/taracallback` → `govsso.ria.ee/consent/init` → `www.eesti.ee/timur/authenticate`. Cookies afterwards: `JWTTOKEN` (path `/`) and `SESSION` (path `/timur`).

**Session.**

- `GET /timur/jwt/userinfo` → 200 with `personalCode` (`EE<11 digits>`), `fullName`, `loginExpireDate` (ms), `govsso.expiration` (s) and `representedParty`. Without a valid session: **400 with an empty body**. The plugin checks the earlier of the two expiries.
- `GET /timur/jwt/extend-jwt-session` → 200, empty body, a new `JWTTOKEN`; the old token stops working at once. Both times are full again afterwards.
- `GET /timur/jwt/representable-parties` and `POST /timur/jwt/select-representable-party-by-code` exist but are not used: the plugin has no identity switching.

**Status mapping.** The session check (`Liveness`, `CompleteLogin`, `Refresh`) treats 400 and 401 as `tara.ErrExpired` and 403 as `tara.ErrMaybeExpired`. The `userinfo` read a tool starts with treats 400, 401 and 403 as `tara.ErrMaybeExpired`. A data request treats 401 and 403 as `tara.ErrMaybeExpired` and every other non-200 status as `upstream_failure`, never repeating a body. One exception: in `health_insurance` a part that fails with a status other than 400, 401 or 403 is left out and named in `unavailable` instead of failing the tool.

**Andmejälgija** (cookie only):

- `GET /andmejalgija/api/v1/data-systems` → 23 registers.
- `GET /andmejalgija/api/v1/usages?dataSystemCodes=<keys>` → usage rows, plus `failedResponseDataSystems` and `partiallyLoadedSystems`. The server does not filter by date; the plugin does.

**Personal page** (all `GET` under `/api`, cookie only):

- `/api/xroad/v3/rr/kodanik/info`
- `/api/xroad/v3/politsei_ja_piirivalveamet/kodanik/dokumentide_loetelu`
- `/api/xroad/v2/liiklusregister/kodanik/juhilubade_loetelu`
- `/api/xroad/v2/liiklusregister/kodanik/soidukite_loetelu?size=100`
- `/api/xroad/v2/kinnistusraamat/kodanik/kinnistud_loetelu?size=100`
- `/api/xroad/v2/haigekassa/kodanik/info`
- `/api/xroad/v2/haigekassa/kodanik/euroopa_ravikindlustuskaart`
- `/api/xroad/v2/haigekassa/kodanik/hambaravi_jaak`
- `/api/xroad/v2/haigekassa/kodanik/proteesiravi_jaak`
- `/api/xroad/v2/haigekassa/kodanik/konto`
- `/api/xroad/v2/digilugu/kodanik/tervisetoendid`
- `/api/xroad/v1/tkis/kodanik/tvhtoend`
- `/api/xroad/v2/notar/kodanik/tehingute_loetelu`
- `/api/xroad/v2/haigekassa/kodanik/tvl_loetelu?fromDate&toDate&size`
- `/api/xroad/v1/vpt?date=YYYY-MM-DD` (without `date` the portal answers 500)

A `kodanik` route answers with the person's own data even under a company session; the plugin therefore refuses a company session before reading any personal route.

**Company routes** (measured, not exposed by this plugin): they answer only while the session represents a company, and `/syndmusteenused/business-event-service-etk-api/obligations/summary` answers only under the person.

The tests are synthetic: `MARI MAASIKAS`, `48001010001`, car `123ABC`, passport `KX0000000`, and one JSON fixture per endpoint in `testdata/`.

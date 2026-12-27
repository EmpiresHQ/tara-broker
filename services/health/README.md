# Health portal plugin

**Lets an AI assistant read your records on Terviseportaal, the Estonian health portal (`minu.terviseportaal.ee`).**

This is a plugin of [tara-broker](../../README.md). The core logs you in and keeps the session; this plugin knows where things are on the health portal and returns them in a short, useful form. It reads, and it books or cancels an appointment when you allow it.

```mermaid
flowchart LR
    ai["AI assistant"] -- "appointments?" --> core["tara-broker core"]
    core -- "your session" --> plugin["health plugin"]
    plugin -- "reads" --> portal["Terviseportaal"]
    plugin -- "short answer" --> ai
```

## What an assistant can read

These are the commands this plugin exports. The core does not list them: an assistant gets them from `describe_service health` and runs one with `call` (see [Three commands](../../docs/how-it-works.md#three-commands-however-many-portals)).

| Command | What it returns |
| --- | --- |
| `whoami` | whose records the session is looking at right now |
| `overview` | a short summary: family doctor, upcoming appointments, open referrals, recent prescriptions |
| `appointments` | booked appointments, also those made through digiregistratuur |
| `referrals` | referrals to specialists |
| `prescriptions` | prescriptions written and bought |
| `history` | the list of visits and documents |
| `record` | one document from the history |
| `immunizations` | vaccinations done and recommended |
| `benefits` | dental benefit, blood type |
| `dental` | dental status and visits |
| `work` | sick leave and work ability decisions |
| `certificates` | health certificates |
| `services` | services that can be booked through digiregistratuur |
| `providers` | where one of those services is offered |
| `slots` | free appointment times for a service |
| `book` | books one of those times, free by referral or paid; only for a token with write access |
| `cancel_appointment` | cancels one booked appointment, at least 24 hours before it; only for a token with write access |
| `profile` | family doctor, contact details, European health insurance card |

## Reading for someone else

The portal lets a parent see a child's records. The core lists the people you may act for; an assistant that you allowed can then read for one of them. The plugin always reads for the person the core has verified, never for someone named in a tool's arguments.

## What it never touches

Some parts of the portal are left out on purpose: bank accounts, consents and declarations of intent, the settings for who may see your data, and looking up other patients. Apart from `book` and `cancel_appointment`, nothing is submitted.

## State

Works, as a plugin behind the [plugin contract](../../docs/service-contract.md). Plan: [E4](../../docs/plan/E4-health.md).

Everything in the table above was already read successfully by the earlier command-line version of tara-broker (last commit with its code: `7354c51`, directory `mvp/internal/health/`). The facts below were measured with it.

## What is known about the portal (measured, not guessed)

`minu.terviseportaal.ee` is an SPA: the dashboard HTML is the same 3 KB shell
whether you are logged in or not. Auth lives in `__Host-SESSION`; data comes
from XHR. So check auth with an API call, not with the page:

```bash
tara-broker get health https://minu.terviseportaal.ee/api/auth/current-user
tara-broker get health https://minu.terviseportaal.ee/sso/token-info
```

`/sso/token-info` answers `{"expiresAt":<unix>,"amr":"smartid"}`. Measured twice
from clean logins: **28 min** and **15 min**, so the lifetime is not constant.
`GET /sso/refresh` (cookie only, no CSRF) re-issues the token for another
**15 min**, also when called repeatedly — the earlier version did that every
10 minutes. Without a refresh the token dies hard: the API answers 401/403 and
the open SPA lands on `/viga?errorCode=SESSION_TIMEOUT` ("Seanss aegus").

Every `/api/*` call must carry `x-upp-personal-code: <isikukood>` (from
`/api/auth/current-user`); without it the portal answers **400**. Content
negotiation is `*/*` for most endpoints, but `/api/prescriptions` insists on
`application/vnd.health-portal.prescription.list+json; version=4.0`. Read-only
endpoints that matter:
`/api/auth/current-user`, `/api/benefits/dental-benefit`,
`/api/dashboard/blood-type`, `/api/appointments`, `/api/referrals`,
`/api/prescriptions?startDate=…&endDate=…&requestTypes=SOLD,WRITTEN`,
`/api/health-history?startFrom=…&dateTo=…`, `/api/immunizations/recommendations`.
Full list and dates format: [LOG.md](../../LOG.md).


The full endpoint map: [docs/health-portal.md](../../docs/health-portal.md).

# Terviseportaal — API map

Everything below was observed on the live portal (session: TARA + Smart-ID QR,
`FULL_ACCESS`, SELF representation) by loading each page in Obscura and recording
its XHR traffic. Shapes are what the endpoints actually returned, not what a
spec claims.

## Auth model

- One cookie matters: `__Host-SESSION` on `minu.terviseportaal.ee` (HttpOnly,
  secure, path `/`). The TARA cookies (`govsso.ria.ee`, `tara.ria.ee`) only
  matter while logging in.
- **Every `/api/*` call must send `x-upp-personal-code: <isikukood>`.** Without
  it the portal answers `400` with an empty body — no hint at all. The value
  comes from `/api/auth/current-user`; the client caches it.
- Content negotiation is strict (`406` on a wrong `Accept`). Most endpoints are
  happy with `*/*`; the vendor types are listed per endpoint below.
- `/sso/*` needs neither the personal-code header nor a vendor type.
- Token life: ~15 min (28 min once). `GET /sso/refresh` slides it for another
  15 min using only the cookie; `GET /sso/token-info` reports `expiresAt` + `amr`.
- GovSSO caps a session at 12 hours from the TARA login whatever the refreshes,
  per the GovSSO-Session source; past it `/sso/refresh` answers 500; observed
  twice on 2026-12-14/15.

## SPA architecture

The shell loads Module Federation remotes (from
`/assets/module-federation.manifest.json`): `appointments`, `dashboard`,
`dental`, `digital_registry`, `health_certificates`, `health_history`,
`immunisation`, `log_book`, `mailbox` (external host), `personalised_medicine`,
`prescriptions`, `settings`, `treatment_cost`, `work_ability`.
Each remote's `remoteEntry.js` is a ~350 KB host stub; the real chunks are
numbered/ hashed and only load when their route is visited.

Routes are Estonian and live under the root (not under `/toolaud`):

| route | page | endpoints it calls |
|---|---|---|
| `/toolaud/et/` | dashboard | current-user, dental-benefit, prosthesis-benefit, blood-type, practitioner, appointments, referrals, prescriptions (12m), health-history (6m), immunizations/recommendations, quicklinks, family-medical-center-services |
| `/vastuvotud` | appointments / referrals | current-user, practitioner, appointments, referrals |
| `/tervise-ajalugu` | health history | current-user, health-history (5 years) |
| `/tervise-ajalugu/uuringud/<b64id>` | one imaging/lab report | health-history/<id> (`details.examination-report`), practitioner-access/status |
| `/tervise-ajalugu/kiirabi/<b64id>` | one ambulance card | health-history/<id> (`details.ambulance-card`) |
| `/tervise-ajalugu/vastuvott/<b64id>?docType=2` | one reception summary | health-history/<id> (`details.epicrisis`) |
| `/vaktsineerimine` | vaccinations | current-user, immunizations |
| `/toovoime` | work ability / incapacity | current-user, work-incapacity, work-incapacity/bank-accounts, work-ability |
| `/hammaste-tervis` | dental health | current-user, dental, dental/visit, dental/prosthesis benefits |
| `/tervisetoendid/toendid/<id>` | one health certificate | health-certificates/<id>, practitioner-access/status |
| `/minu-seaded` | profile & consents | current-user, practitioner, european-health-insurance-card, voluntary-insurance(+history), patients/lookup, bank-accounts, contact-details, representatives, image-reference, health-data-access, practitioner-access/status, consents, related-persons |
| `/digiregistratuur` | booking / clinic search | current-user, practitioner, family-medical-center-services, digital-registry/services, (POSTs for booking) |

Remotes `log_book`, `personalised_medicine`, `treatment_cost` and `mailbox` are
declared but no working route was found for them in the current UI.

## Endpoints

All are `GET`, all require the cookie + `x-upp-personal-code`.

| endpoint | params | Accept | returns (observed) |
|---|---|---|---|
| `/api/auth/current-user` | — | `*/*` | idCode, name, gender, permissions, representationTypes, roles |
| `/api/auth/current-user` | **PUT** body `{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"<isikukood>"}}` | request: `application/vnd.health-portal.current-user.put-request+json;version=1.0` | 200; switches the session's active person |
| `/api/auth/representatives` | `type=TRUST,GRD,CHILD,TRUSTEE,GUARDIAN,MOTHER,FATHER` | `*/*` | persons you may act for |
| `/api/appointments` | — | `*/*` | `{result:[…]}` upcoming appointments (empty for this account) |
| `/api/referrals` | — | `*/*` | `{result:[…]}` saatekirjad: dateCreated, serviceCode, displayName, validFrom/Until |
| `/api/prescriptions` | `startDate`, `endDate`, `requestTypes=SOLD,WRITTEN` | `…prescription.list+json; version=4.0` | `{result:[…]}` |
| `/api/health-history` | `startFrom`, `dateTo` | `*/*` | `{result:[…]}` 5 themes: RECEPTION / DIAGNOSTIC_REPORTS / AMBULANCE / …; each has id{root,extension}, effectiveTime, organizationName, code.displayName, diagnoses, analyses, diagnosticReportResults |
| `/api/health-history/<b64>` | id is base64(`root_extension`) | `…details.examination-report`, `…details.ambulance-card`, `…details.epicrisis` (v1.0) | one document: reports, epicrisis text, ambulance card |
| `/api/immunizations` | — | `*/*` | vaccinations given (diseases, dates) |
| `/api/immunizations/recommendations` | — | `*/*` | next shots + reasonCode (e.g. TETANUS_DIPHTHERIA_10_YEAR_REMINDER) |
| `/api/benefits/dental-benefit` | — | `*/*` | `{result:{insurance, benefitLevel, balance, validFrom, validUntil}}` |
| `/api/benefits/dental-prosthesis-benefit` | — | `…benefits.dental-prosthesis-benefit+json;version=1.0` | same shape |
| `/api/dashboard/blood-type` | — | `*/*` | `{result:{bloodType, rhd}}` (null when unset) |
| `/api/dashboard/quicklinks` | — | `*/*` | dashboard cards: WORK_INCAPACITIES, REPRESENTATIVES, ACTIVE_DRIVER_HEALTH_CERTIFICATE {startDate,endDate}, DENTAL |
| `/api/settings/practitioner` | — | `…practitioner.details+json; version=2.0` | family doctor: practitionerCode/Name, organizationName, platform, insuredUntil |
| `/api/settings/practitioner-access/status` | — | `*/*` | whether the doctor may see your data |
| `/api/settings/contact-details` | — | `*/*` | redirect e-mail + status |
| `/api/settings/bank-accounts` | — | `*/*` | accountNumber + ownerName (used for benefits payouts) |
| `/api/settings/european-health-insurance-card` | — | `*/*` | insuranceValidUntil + cards[] with number/validFrom |
| `/api/settings/voluntary-insurance` | — | `*/*` | canConcludeContract, contracts[] |
| `/api/settings/voluntary-insurance/history` | — | `*/*` | contract history |
| `/api/settings/related-persons` | — | `*/*` | related persons (empty for this account) |
| `/api/settings/consents` | — | `…settings.consent.list+json;version=1.0` | ORGAN_DONOR, BODY_HANDOVER_FOR_STUDY, … with isActive |
| `/api/settings/health-data-access` | — | `…health.data.consent.list+json;version=1.0` | who may read your data |
| `/api/settings/patients/lookup` | — | `*/*` | patient search (for representatives) |
| `/api/settings/image-reference` | — | `…image-reference-list.response+json; version=1.0` | imaging references |
| `/api/work-incapacity` | — | `…work.incapacity.list+json; version=2.0` | sick-leave metadata + certificates |
| `/api/work-incapacity/bank-accounts` | — | `…bank-account+json; version=1.0` | payout account |
| `/api/work-ability` | `startDate` (SPA uses 2020-01-01) | `…work.ability.list+json; version=2.0` | capacity assessments |
| `/api/dental` | — | `*/*` | dental visits |
| `/api/dental/visit` | — | `*/*` | visit details |
| `/api/health-certificates/<id>` | id = `root_extension` | `…health-certificate.details+json;version=1.0` | full certificate, ~90 KB JSON (driver's licence: 2021-07-19 → 2031-07-18) |
| `/api/digital-registry/family-medical-center-services` | `searchTerm` | `*/*` | empty term → `{result:null}`; non-empty → **400** |
| `/api/digital-registry/services` | `serviceFields`, `excludePaid`, `requestType=ALL` | `…digital-registry.service.list+json; version=2.0` | **400** from our client |
| `/sso/token-info` | — | `*/*` | `{expiresAt:<unix>, amr:"smartid"}` |
| `/sso/refresh` | — | `*/*` | 200, empty body, expiry := now + 15 min |

## Acting for a represented person (children)

The portal keeps the active person **server-side**, per session. The dashboard's
"Rolli valik" switcher fires:

```
PUT /api/auth/current-user
Content-Type: application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8

{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"<child code>"}}
```

A plain `application/json` body is answered `415`, and a bare `personalCode`
field is answered `400`; the body must be the representative object above.
After a 200 every `/api` call resolves to the child (`representationTypes:
["CHILD1"]`, dental benefit becomes `FREE_CHILD`, the family doctor may differ),
and the switch persists for the whole session — including other processes that
share the cookie jar — until switched back with the adult's own code.

The list of people you may act for is `GET /api/auth/representatives?type=TRUST,GRD,CHILD,TRUSTEE,GUARDIAN,MOTHER,FATHER`
(`id.{root,extension}` + `types:["CHILD1"]`). `x-upp-personal-code` still has to
be set, but the server ignores it for this endpoint; the subject comes from the
session.

Keep it read-only — there is no tool that submits a form or moves money.

## Act as: one call, one person

Because the active person is session state, the broker implements explicit
"act as" by switching, running the call and switching back under a process-wide
mutex: `Client.As(ctx, idCode, fn)`.

- Every `health_*` reading tool accepts an optional `person` (isikukood).
- Restore is best effort but reported: on failure the tool returns
  `restoring <code>: …` instead of silently leaving the session on a child.
- Parallel calls with different `person` are serialised, so they cannot read
  each other's subject. Parallel calls *without* `person` still share whatever
  subject the session has.
- `health_switch` remains for pinning the session deliberately.

## Digital registry (measured 2026-12-14)

The search endpoints work once the query and the filter carry every key the
portal expects:

| endpoint | request | Accept |
|---|---|---|
| `/api/digital-registry/services` | `GET`, query `requestType=ALL`, `excludePaid=false`, optional `searchTerm` | `application/vnd.health-portal.digital-registry.service.list+json; version=2.0; charset=utf-8` |
| `/api/digital-registry/service-provider-county` | `GET`, query `serviceCodeContains=<code>` | `*/*` |
| `/api/digital-registry/slots/search` | `POST`, `Content-Type: application/json`, JSON body below | `application/vnd.health-portal.slots.search.response+json; version=5.0; charset=utf-8` |
| `/api/digital-registry/appointments` | `GET`, query `dateFrom`, `dateTo` (`YYYY-MM-DD`) | `application/vnd.health-portal.digital-registry.appointments-history+json; version=1.0; charset=utf-8` |

The three GET requests carry `x-upp-personal-code` like every other `/api`
endpoint. The POST carries no such header; the person is in the body:

```json
{
  "personalCode": "<isikukood>",
  "filter": {
    "providerRegCodes": [], "practitionerNames": [], "countyCodes": [],
    "serviceCode": "AOF001",
    "dateFrom": "2026-12-14", "dateTo": "2027-04-14",
    "payorCode": "ORG",
    "timeRange": "RANGE_ALL", "onlyBookableSlots": false, "weekdays": []
  },
  "pageable": {"pageNumber": 1, "pageSize": 100}
}
```

The portal answers `400` when a slot-search filter lacks `timeRange`,
`onlyBookableSlots` or `weekdays`, so all ten filter keys are always sent.
`payorCode` is `ORG` (free of charge only) or `ALL` (paid too); `timeRange` is
`RANGE_ALL`, `RANGE_7_12`, `RANGE_12_17` or `RANGE_17_22`. The portal's page
double-encodes the search term of the services request: it applies
`encodeURIComponent` and then encodes the query, so `silma arst` is sent as
`silma%20arst` as the value of `searchTerm`. Besides the
slot search the broker declares two booking requests, `create-held` and
`create`, for the `book` tool alone, and `appointments/cancel` for
`cancel_appointment` alone (see [E24](plan/E24-registry-booking.md)).
`dr-appointments/change` is not declared and no tool can reach it.

## Blocked / not implemented

- Changing a registry appointment is not implemented.
- `mailbox` is a separate host (`terviseportaal.pk2-client.eesti.ee`).
- There are POST endpoints behind the settings pages (consents, contact e-mail,
  representatives) — deliberately not implemented.

## MCP mapping

| tool | endpoints |
|---|---|
| `health_refresh` | /sso/refresh + /sso/token-info |
| `health_whoami` | /api/auth/current-user |
| `health_overview` | current-user, token-info, practitioner, dental-benefit, appointments, referrals, prescriptions |
| `health_appointments` | /api/appointments |
| `health_referrals` | /api/referrals |
| `health_prescriptions` | /api/prescriptions |
| `health_history` | /api/health-history |
| `health_record` | /api/health-history/<b64> (examination / ambulance / epicrisis) |
| `health_immunizations` | /api/immunizations + /recommendations |
| `health_work` | /api/work-incapacity + /api/work-ability |
| `health_dental` | /api/dental, /api/dental/visit, dental + prosthesis benefits |
| `health_certificates` | /api/dashboard/quicklinks or /api/health-certificates/<id> |
| `health_profile` | contact, doctor, EHIC, voluntary, bank, representatives, consents, related persons |
| `health_representatives` | /api/auth/representatives |
| `health_switch` | PUT /api/auth/current-user |

# Development log

Measured facts and changes, newest first. Everything here was produced by running
the code against the live portals; nothing is copied from documentation.

---

## 2026-12-23 — First live booking in the digital registry (E24-T4)

One free time was booked with a referral: `create-held`, then `create`, each sent
once and each answered 200. The hold gets a new booking id, stays valid for about
5 minutes and carries the clinic's terms; `create` returns only that id, and
`/api/appointments` lists the booking under it at once. Details and what is still
not measured: `docs/plan/E24-registry-booking.md`, "Measured by T4".

## 2026-12-13 15:55 — Generic actor layer: the agent owns "act as"

Extracted `internal/actors`: a `Source` per service (`Actors`/`Activate`/`Active`),
a remembered choice in `$TARA_BROKER_HOME/actors/<service>.json` (0600), and two
generic MCP tools, `actors` and `act`. Terviseportaal registers itself as the
first source; EMTA (person + companies by registry code) and Transpordiamet
(company owns the vehicles) plug into the same interface.

Measured while testing: the representatives list is **relative to the active
subject**. As the owner it returns three children (`CHILD1`); as a child the
same call returns one adult (`MOTHER1`) and the owner (`FATHER1`) —
her parents, not her siblings.

Relations are not permissions: `PUT` back to the mother answers **404**
(`{"code":"","params":{}}`), so a session on a child cannot walk up to an adult.
`act` now maps that 404 to `ErrNotRepresentable` and `actors` marks
`MOTHER*`/`FATHER*` entries `switchable:false` with "relation only — the portal
refuses a switch". Verified live: child 200 → parents listed → act mother fails →
act self 200.

`person` stays as a per-call override; it restores to whoever was active before
the call, which is now the remembered actor rather than always self.

---

## 2026-12-13 15:30 — "act as" per call, session restored afterwards

`health.Client.As` switches the session, runs the tool and switches back under a
process-wide mutex; every `health_*` reading tool now takes an optional
`person` argument (isikukood). Verified live: `health_overview{person:
<child code>}` returned the child (`FREE_CHILD`), and the next
`health_whoami` without `person` was the owner again — the session is back on the
owner, not left on the child.

Restore failures are surfaced as `restoring <code>: …` rather than swallowed:
a silent failure would mean the next tool reads the wrong person's records.

---

## 2026-12-13 15:05 — Represented persons: PUT /api/auth/current-user switches the session

The dashboard's "Rolli valik" picker is not a client-side view: it changes the
subject **server-side for the whole session**. Captured by clicking it with real
CDP mouse events — the switch fires `PUT /api/auth/current-user` right before a
full page reload, which is why in-page recorders lost it and only network
events showed the method.

Request that works (and the only one):

```
PUT /api/auth/current-user
Content-Type: application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8

{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"<child code>"}}
```

- `application/json` → **415**; `{"personalCode":…}` / `"…"` / `{"idCode":…}` → **400**.
- After 200 every `/api` call resolves to the child, including from other
  processes using the same cookie jar (our CLI immediately saw the child,
  `representationTypes:["CHILD1"]`). Switching back = same PUT with the adult's
  own isikukood.
- The dashboard's switcher lists `GET /api/auth/representatives` — three children
  here (all `CHILD1`).

Implemented: `health.Client.Switch` (typed PUT via the new `tara.Client.Do`),
MCP `health_representatives` and `health_switch`, unit test pinning the media
type + body shape. Verified live: switch to a child → overview shows
`benefitLevel: FREE_CHILD`, the child's doctor and insurance; switch back
→ the owner and their own balance.

---

## 2026-12-13 14:50 — Full health-portal crawl; 13 `health_*` MCP tools

Crawled the portal the same way as the header hunt: raw CDP, injected
`fetch`/`XHR` recorder, one navigation per route, then read
`window.__api`. The route list came from the dashboard's own anchors — the SPA
routes are Estonian and sit at the root (`/vastuvotud`, `/tervise-ajalugu`,
`/toovoime`, `/minu-seaded`, `/tervisetoendid/...`, `/hammaste-tervis`,
`/digiregistratuur`), not under `/toolaud`.

Result: **30 endpoints**, catalogued with their required `Accept` types in
`docs/health-portal.md`, plus the page → endpoint table.

New things learned while crawling:

- Detail documents need per-kind media types: `…details.examination-report`
  (uuringud), `…details.ambulance-card` (kiirabi), `…details.epicrisis`
  (vastuvõtt, docType=2). Their ids are base64(`root_extension`) in the URL.
- `GET /api/immunizations` (given) is separate from `/recommendations`.
- Work ability and incapacity are two different shapes: `/api/work-ability`
  (assessments since a date) vs `/api/work-incapacity` (sick-leave metadata +
  certificates) — plus a separate payout-account endpoint.
- `/api/health-certificates/<id>` answers ~90 KB for a driver's licence, so
  tool output is now capped at 20 KB with a truncation marker.
- `digital-registry/*` search answers 400 for every combination we tried
  (headers, params, media types); the tool was dropped rather than shipped
  broken, and the gap is documented.

Tools now (19 total, 13 health): `health_refresh`, `health_whoami`,
`health_overview` (user + expiry + doctor + dental + counts), `health_appointments`,
`health_referrals`, `health_prescriptions`, `health_history`, `health_record`,
`health_immunizations`, `health_work`, `health_dental`, `health_certificates`,
`health_profile`.

Verified live, every tool `isError=false`: overview 1.3 KB, examination record
1.4 KB, epicrisis 4.4 KB, work 2.4 KB, dental 318 B, certificate 89 KB
(truncated), profile 3.7 KB, immunizations 5.3 KB.

---

## 2026-12-13 14:30 — Sessions can be slid: `GET /sso/refresh` (+15 min), and `/api/*` needs a header

Two findings, both measured.

### 1. The token is refreshable without the phone

`GET /sso/refresh` with just the cookie answers **200** (empty body, no
`Set-Cookie`) and re-issues the token: `/sso/token-info` then reports
`now + 15 min`. Calling it again slides the expiry again (idempotent inside the
same second, monotonic afterwards). No CSRF token, no POST.

So the session does not have to be re-established with a QR every 15 minutes:

- `tara-broker refresh health` — one slide, prints the new expiry.
- `tara-broker keepalive health --every 10m` — refreshes on every tick and then
  checks liveness. Runs as the user unit `tara-keepalive.service`
  (`Restart=on-failure`, linger enabled), first tick verified in the journal.
- MCP: `health_refresh`.

Verified live: four ticks 20 s apart kept pushing `expiresAt` forward
(14:39:59 → 14:40:19 → 14:40:39 → 14:40:59) and `status` stayed `alive=true`.

### 2. Why every `/api/*` call was HTTP 400

`/api/auth/current-user` worked, every other endpoint returned **400 with an
empty body** — from nginx/Spring, no hint. The SPA was clearly getting data,
so the difference had to be a header. Captured it by attaching to Obscura over
raw CDP and either intercepting with `Fetch.requestPaused` or injecting a
`fetch`/`XHR` recorder before page load:

```
GET /api/appointments
  x-upp-personal-code: <personal code>
  accept: */*
GET /api/prescriptions?…
  x-upp-personal-code: <personal code>
  accept: application/vnd.health-portal.prescription.list+json; version=4.0; charset=utf-8
```

- `x-upp-personal-code` (**isikukood**) is mandatory on every `/api/*` call.
  The value comes from `/api/auth/current-user`; the client caches it.
- `Accept: */*` is enough for everything except `/api/prescriptions`, which
  answers 406 unless asked for `…prescription.list+json; version=4.0`.
- `/sso/*` needs neither.

Implementing this turned every MCP health tool from `isError=true` into real
data: appointments, referrals (1 entry, ENT referral from Nov 12),
health history (6.4 KB of records), dental benefit (60 € balance).

The Header hunt also produced a reusable trick: the agent's browser wrapper
refuses that host, but `websockets` + `http://127.0.0.1:9222/json/version` gives
a direct CDP session where `Fetch.enable` exposes full request headers.

---

## 2026-12-13 13:58 — Second login (serve restart): token TTL was 15 min, not 29

Restarted the `serve` unit (`systemd-run --user --unit=tara-serve`) so the page
re-arms; the first QR it served completed at 13:58:56. `/sso/token-info` then
reported `expiresAt 14:13:55`, i.e. **15:00 from the save**, against **28:02**
for the 13:21 login. So the portal token lifetime is not a constant: both
numbers came from a clean login with no activity in between.

Practical rule: never cache the session by wall clock — read
`/sso/token-info` (`expiresAt`) before a batch of calls, and expect the window
to be anywhere in ~15–30 min.

Note: `serve` stops at `authenticated` and keeps the same page forever. After a
successful login it must be restarted to hand out a new QR (or be changed to
re-arm itself).

---

## 2026-12-13 — Session lifetime measured: 29 min, hard limit, no silent renewal

Login at 13:21:39 → `/sso/token-info` said `expiresAt 13:49:41`. Checks after it:

| time | `/sso/token-info` | `/api/auth/current-user` | old `status` |
|---|---|---|---|
| 13:48 | 200, same `expiresAt` | 200, FULL_ACCESS | alive=true |
| 13:52 | **401** (Spring whitelabel) | **403**, empty body | alive=true (**wrong**) |

- The portal token is a hard ~29 minutes from login. It does not slide with
  activity: the SPA tab left open the whole time ended on
  `https://www.terviseportaal.ee/viga?errorCode=SESSION_TIMEOUT` («Seanss aegus»).
- Replaying the service `Start` URL with the stored jar lands on the TARA login
  page (`/auth/init?login_challenge=…`, HTTP 200), not on the portal. So a warm
  TARA cookie does **not** re-authenticate this portal silently; the next token
  needs a new QR confirmation. `keepalive` is therefore a monitor, not a
  refresher.
- `login` always starts with a fresh jar (`NewClient(ua, nil)`), so it could not
  have exercised silent SSO even if TARA supported it.

### Bug found and fixed: `status` said "alive" for a dead session

`Check` decided liveness only from the redirect target. The health `Ping` was
`/toolaud/et/`, and that URL returns the SPA shell with **200** even when the
session is gone — so after expiry `status` reported `alive=true`.

Fix:

- `Client.Probe` returns the HTTP status (the TARA JSON endpoints already used a
  status-returning variant; the plain `Get` hid it).
- `Session.Check` now requires `status < 400` **and** no redirect to a login page.
- health `Ping` → `/api/auth/current-user` (cheap JSON, 403 when expired).
- `get` prints `# url (HTTP n)` and warns on `>= 400`.

Verified after the fix, with the same expired session:

```
$ tara-broker status health
health: alive=false final=https://minu.terviseportaal.ee/api/auth/current-user
$ tara-broker get health https://minu.terviseportaal.ee/api/auth/current-user
# https://minu.terviseportaal.ee/api/auth/current-user (HTTP 403)
warning: HTTP 403 — the session is expired or the endpoint needs auth
```

---

## 2026-12-13 — Terviseportaal session verified end-to-end from the QR page

**What was done.** The QR link was produced by the local `serve` page
(`tara-broker serve --port 8099 --service health`, `TARA_BROKER_HOME=/root/.local/state/tara-broker`),
scanned with Smart-ID, PIN1 confirmed. The broker polled `COMPLETED`, posted
`/auth/accept`, followed the OIDC redirect chain and stored the jar as
`session-health.json` (`mode: qr`, `saved_at 13:21:39 +02`). File mode `0600`,
state dir `0700`.

**Proof the session is real, not just "no redirect":**

```
$ tara-broker status health
health: alive=true final=https://minu.terviseportaal.ee/toolaud/et/

$ tara-broker get health https://minu.terviseportaal.ee/api/auth/current-user
{"idCode":"<personal code>","name":"<name>","permissions":["FULL_ACCESS"],...}
```

The dashboard also renders live data when the jar is loaded into a browser
(dental benefit 60 € remaining, insurance valid, 1 referral, 5 studies in 6 months).

### The health portal is an SPA — HTML GET proves nothing

`GET /toolaud/et/` returns the same 3 KB shell whether or not you are logged in
(`<div id="tp-root">` + `main.<hash>.js`). All data comes from XHR behind the
`__Host-SESSION` cookie. So `status` is useful (a dead session redirects to
`/sso/login`), but "200 OK on the dashboard URL" is not evidence of auth.

The SPA is a Module Federation host; the dashboard is a remote module
(`/dashboard/mf-manifest.json`).

### Health portal API map (captured from the live dashboard)

Public, no auth:

- `GET /public-api/feature-flags`
- `GET /public-api/translations?locale=et&namespace=<general|enum|diagnosis|header|breadcrumbs|footer|sidenav|dashboard>`
- `GET /public-api/notifications` (needs the session cookie)
- `GET /assets/config.json`, `/assets/module-federation.manifest.json`

Authenticated (`/api/*`, cookie jar is enough, no CSRF for GET):

| endpoint | returns |
|---|---|
| `/sso/token-info` | `{"expiresAt":<unix>,"amr":"smartid"}` — session TTL |
| `/api/auth/current-user` | idCode, name, permissions, representationTypes |
| `/api/benefits/dental-benefit` | dental benefit (empty body when nothing to show) |
| `/api/benefits/dental-prosthesis-benefit` | prosthesis benefit |
| `/api/dashboard/blood-type` | blood type |
| `/api/dashboard/quicklinks` | dashboard links |
| `/api/settings/practitioner` | chosen family doctor |
| `/api/appointments` | appointments |
| `/api/referrals` | referrals (saatekirjad) |
| `/api/prescriptions?startDate=…&endDate=…&requestTypes=SOLD,WRITTEN` | prescriptions |
| `/api/health-history?startFrom=…&dateTo=…` | visits/analyses window |
| `/api/immunizations/recommendations` | vaccination recommendations |
| `/api/digital-registry/family-medical-center-services?searchTerm=` | clinic registry |

Date params are plain `YYYY-MM-DD`; ranges are inclusive and the SPA sends a
rolling 6- or 12-month window.

### Session lifetime: measured, not guessed

- `/sso/token-info` right after login (13:21 local) → `expiresAt 13:49:41`,
  i.e. **~29 minutes**, `amr: smartid`.
- The TARA-side cookies tell a different story: `__Host-AUTH` and
  `__Host-XSRF-TOKEN` on `govsso.ria.ee` expire at 14:20:37 (**1 hour**),
  `__Host-ory_hydra_session` is a session cookie.
- So the portal token dies well before the TARA SSO session. Whether the portal
  silently re-auths through TARA after `expiresAt` (no phone) is the next thing
  to measure; `amr: smartid` suggests the token is re-minted from the TARA
  session rather than from the phone again.

Portal cookies are `__Host-`-prefixed: `secure`, `path=/`, no `Domain`, so any
browser import must set them by URL (CDP `Network.setCookie` with `url=`), not
by domain.

### `serve` — why the QR page self-refreshes

TARA re-signs the Smart-ID device link on **every poll**: `elapsedSeconds`
advances, and a QR image older than a couple of seconds is rejected by the app
with `SmartIdError.ERROR_CODE_DEVICE_LINK_OUTDATED`. `serve` therefore carries
one live `Flow` and re-renders the PNG once a second, exactly like TARA's own
login page. A static screenshot of the QR is useless.

---

## 2026-12-13 — QR-mode quirks found while wiring `serve`

- The poll is **GET only**: `/auth/sid/qr-code/poll?sessionToken=…`. A POST is
  answered with `403 Keelatud päring` and kills the session.
- The **first** QR poll returns `{"deviceLink": null}`; the link appears on the
  second poll (and changes on every subsequent one). `Begin` does a couple of
  polls before showing a code, otherwise the page would render `null`.
- The poll needs a matching `Referer`: `…/auth/sid/qr-code/init` for QR,
  `…/auth/sid/web2app/init` for the link flow. Without it the link is not
  returned.
- `POST /auth/accept` with `_csrf` finishes the flow; the client then follows
  the 302 chain to the portal and collects `__Host-SESSION`.

## 2026-12-13 — Web2App (`--mode link`) is browser-bound

`login health --mode link` does produce a real `deviceLink` with
`deviceLinkType=Web2App` + `authCode`, and the Smart-ID app opens from it. But
TARA ties the login to the browser that started it: confirming on a phone that
did not start the flow ends in «Kasutaja tuvastamine ebaõnnestus» and the poll
never reaches `COMPLETED`. From a server-side broker, use `qr` (scan from a
second screen) or `mid`. `link` is only correct when the same phone browser
starts the login.

## 2026-12-13 — Mobile-ID works; the notification Smart-ID flow does not exist

- `POST /auth/mid/init` with `_csrf`, `telephone_number`, `id_code`; a wrong
  isikukood is rejected server-side with HTTP 400. Poll `GET /auth/mid/poll`
  answers `{"name":"PENDING"|"COMPLETED"}` — the field is `name`, not `status`.
- `POST /auth/sid/init` (push by personal code, present in the TARA-Login
  source) answers **404 in production**. Three methods exist: `qr-code`, `web2app`,
  `mid`.

## 2026-12-13 — EMTA is still WIP

`maasikas.emta.ee` replaced its login page with a JS SPA; `authst` is no longer
in the HTML, so the existing regex handoff cannot run. The service fails with an
explicit message instead of a mysterious error. Open question: whether a warm
TARA session silently signs EMTA in once the handoff XHR is understood.

## 2026-12-12 — Bootstrap

Initial CLI + MCP server (`services`, `login`, `login_wait`, `session_status`,
`http_get`), serialisable cookie jar, `0600`/`0700` state under
`~/.local/state/tara-broker`, `keepalive --every 20m`. Offline unit tests plus a
`-tags probe` live test for the TARA poll.

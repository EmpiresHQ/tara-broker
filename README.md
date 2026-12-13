# tara-broker

**Lets your AI assistant read your data from Estonian state portals — after you log in once with Smart-ID or Mobile-ID.**

Estonian state portals (the health portal, the tax office and others) hold a lot of information about you: doctor's appointments, prescriptions, vaccinations, certificates. To see it you log in with Smart-ID or Mobile-ID, and a few minutes later the portal logs you out again.

An AI assistant cannot log in for you: it has no phone and no PIN. So it cannot answer simple questions such as "when is my child's next vaccination due?" or "which prescriptions do I still have?".

tara-broker closes that gap. **You** log in, on your own phone, as usual. tara-broker keeps that login alive and lets the assistants you choose **read** through it.

```mermaid
flowchart LR
    you["You<br/>phone with Smart-ID"]
    ai["Your AI assistants"]
    broker["tara-broker<br/>runs on your own computer"]
    portals["State portals<br/>health portal, later others"]
    you -- "log in once" --> broker
    ai -- "ask a question" --> broker
    broker -- "reads your data" --> portals
    broker -- "answer" --> ai
```

## What it does

- **Keeps you logged in.** A portal session normally ends after about 15 minutes. tara-broker quietly extends it, so you do not reach for your phone every time.
- **Gives assistants a simple way to ask.** An assistant says "show the appointments"; tara-broker fetches them from the portal and returns the useful part.
- **Knows who you may act for.** If the portal lets you see your children's data, an assistant can be allowed to read for one child, for you, or for both — you decide.

## What it never does

- **It never sees your PIN.** You confirm the login on your own phone. tara-broker only shows the QR code.
- **It only reads.** There is no way to submit a form, sign a document or move money through it.
- **It is not a cloud service.** It runs on your own machine, and the data goes from the portal to your assistant and nowhere else.
- **It does nothing by itself.** It logs in only when you press the button, and reads only when an assistant you allowed asks.

## How logging in works

The whole e-state uses one login service, called TARA. tara-broker talks to it the same way a browser does.

```mermaid
sequenceDiagram
    actor You
    participant B as tara-broker
    participant T as State login (TARA)
    participant P as Portal
    You->>B: "Connect the health portal"
    B->>T: start a login
    T-->>B: QR code
    B-->>You: shows the QR code
    You->>T: scan it with Smart-ID, enter PIN1 on the phone
    T-->>B: login confirmed
    B->>P: opens the session
    Note over B,P: tara-broker keeps this session alive from now on
```

## How an assistant reads something

```mermaid
sequenceDiagram
    participant A as AI assistant
    participant B as tara-broker
    participant P as Portal
    A->>B: "prescriptions, for my daughter"
    B->>B: is this assistant allowed to read for her?
    B->>P: switch to her and check it worked
    B->>P: read the prescriptions
    P-->>B: data
    B-->>A: the answer, marked with whose data it is
    Note over B: writes down who asked for what — not the data itself
```

## Who decides what

You are the owner. Each assistant gets its own key, and you choose which people that key may read for. You can take a key back at any time, and a log shows every request an assistant made.

```mermaid
flowchart TB
    owner["You, the owner"]
    k1["Key for assistant A<br/>may read: you"]
    k2["Key for assistant B<br/>may read: one child"]
    log["Log: who asked for what, and when"]
    owner -- "creates, takes back" --> k1
    owner -- "creates, takes back" --> k2
    k1 --> log
    k2 --> log
    owner -- "reads" --> log
```

## Where the project stands

| Part | State |
| --- | --- |
| Login through TARA with Smart-ID QR and Mobile-ID | works |
| Health portal (`minu.terviseportaal.ee`): appointments, referrals, prescriptions, history, vaccinations, certificates and more | works |
| Acting for children | works |
| Command-line tool and a local server for AI assistants (MCP) | works — this is the current version, described under [The current version](#the-current-version) |
| One always-running service with a web page for the owner, a key per assistant and the request log | designed, being built |
| Tax office (e-MTA) and other portals | planned |

The diagrams above show the design the project is moving to. Today's version already logs in, keeps the session alive and reads; the keys per assistant, the owner's web page and the log come with the new service.

## Read more

| Document | What is in it |
| --- | --- |
| [docs/architecture.md](docs/architecture.md) | the design of the new service and the reasons behind it |
| [docs/diagrams.md](docs/diagrams.md) | detailed diagrams |
| [docs/service-contract.md](docs/service-contract.md) | how to add another portal |
| [docs/plan/](docs/plan/README.md) | the development plan, task by task |
| [docs/health-portal.md](docs/health-portal.md) | what was measured about the health portal |
| [LOG.md](LOG.md) | measured facts, in order |

---

## The current version

The rest of this page is the technical reference for the version that works today: a command-line tool and an MCP server on stdio.

Written after finding out that the whole e-state login chain
(`EMTA`, `terviseportaal`, `eesti.ee`, …) funnels through one OIDC provider at
`tara.ria.ee`, which can be driven from plain HTTP: no browser, no contract with
SK ID Solutions, no QR-scanning when you are on a phone.

```
portal  ──302──▶  TARA /auth/init?login_challenge=…  ──▶  Smart-ID (QR | Web2App link)
   ▲                                                        │
   └────── 302 chain + __Host-SESSION cookies ◀── /auth/accept ◀── poll COMPLETED
```

### Status

| portal | flow | state |
|---|---|---|
| `health` — Terviseportaal (`minu.terviseportaal.ee`) | its SSO redirects straight to TARA | works |
| `emta` — e-MTA (`maasikas.emta.ee`) | login page is a JS shell, `authst` is no longer in the HTML | WIP |

`login` produces a real Smart-ID device link and verification code for both
modes; the human step (tap the link / scan the code, PIN1) is the only manual
part. `health` is verified end to end (QR, 2026-12-13): the stored jar returns
`/api/auth/current-user` with `FULL_ACCESS`, and the portal issues data, not a
login redirect.

Measured facts, in order, live in [LOG.md](LOG.md).

### Install

```bash
go install github.com/EmpiresHQ/tara-broker@latest
```

### Use

```bash
tara-broker services                  # portals + stored sessions
tara-broker login health --mode mid --phone +3725555555 --id-code 3xxxxxxxxxx
tara-broker login health --mode qr    # desktop: prints a device link to render as QR
tara-broker status                    # ping stored sessions, alive or redirected to login
tara-broker get health https://minu.terviseportaal.ee/toolaud/et/
tara-broker refresh health            # slide the session (GET /sso/refresh), print new expiry
tara-broker keepalive health --every 10m   # refresh + watch; keeps the session alive indefinitely
tara-broker serve --port 8099         # self-refreshing QR page in a browser
tara-broker mcp                       # MCP server on stdio
```

The token lives ~15 minutes but `GET /sso/refresh` slides it for another 15
without a phone, so `keepalive` is a real refresher, not just a monitor. Ship it
as a user unit so it survives reboots:

```ini
# ~/.config/systemd/user/tara-keepalive.service
[Service]
Environment=TARA_BROKER_HOME=/root/.local/state/tara-broker
ExecStart=/root/.hermes/bin/tara-broker keepalive health --every 10m
Restart=on-failure
[Install]
WantedBy=default.target
```

`serve` keeps one live QR login warm and re-renders the code once a second:
TARA re-signs the Smart-ID device link on every poll, so a static QR image is
rejected as `ERROR_CODE_DEVICE_LINK_OUTDATED` after a couple of seconds.

#### Which mode to use

| mode | who confirms | works from a server-side broker? |
|---|---|---|
| `mid` — Mobile-ID | phone's SIM, PIN1, control code shown in chat | **yes** — the phone-only path |
| `qr` — Smart-ID QR | Smart-ID app scans a code from another screen | yes, if you have a second screen |
| `link` — Smart-ID Web2App | Smart-ID app opened by a universal link | **no**: TARA ties the login to the browser that started it, so a phone tapping the link gets «Kasutaja tuvastamine ebaõnnestus» |

`link` is kept because it is the right flow when the *same* phone browser starts
the login. From a broker that runs elsewhere, use `mid` (no scanning, no second
screen) or `qr`.

#### Mobile-ID

```bash
tara-broker login health --mode mid --phone +3725555555 --id-code 38001010000 --wait 120s
```

TARA starts the SIM exchange; the phone shows a control code that must match the
one printed here, then PIN1 confirms. The person's phone number and personal
code are stored with the pending login (`0600`) and dropped once it completes.

### MCP

```json
{
  "mcpServers": {
    "tara": { "command": "tara-broker", "args": ["mcp"] }
  }
}
```

Tools: `services`, `login`, `login_wait`, `session_status`, `http_get`, plus the
Terviseportaal set: `health_refresh`, `health_whoami`, `health_overview`,
`health_appointments`, `health_referrals`, `health_prescriptions`,
`health_history`, `health_record`, `health_immunizations`, `health_work`,
`health_dental`, `health_certificates`, `health_profile`,
`health_representatives`, `health_switch`, plus the generic `actors` and `act`.
The `login` tool
returns the device link and verification code; show both to the human, then
call `login_wait` to finish the flow and store the session. Call
`health_refresh` before a batch of `health_*` tools — the token lives 15
minutes.

#### Acting for someone else

Identity is agent context: the agent chooses who it is acting for and the broker
keeps that choice. `actors` lists everybody the session may represent (you,
children, later companies), `act` switches and remembers it in
`~/.local/state/tara-broker/actors/<service>.json` — the dashboard reads that
file to *show* the choice, it does not set it.

```
actors                                        # * marks the active actor
act        {"service": "health", "actor": "62108250154"}
health_overview  {"person": "61107040145"}    # one call only, then restored
```

`person` on a single call is a temporary override: switch, run, restore to
whoever was active before. Design notes: [docs/actors.md](docs/actors.md). Everything is read-only — there is no tool that submits a form or
moves money. Full endpoint map: [docs/health-portal.md](docs/health-portal.md).

### What the broker knows about TARA (measured, not guessed)

- Login page: `https://tara.ria.ee/auth/init?login_challenge=…`; CSRF token in
  `<form id="sidQrCodeForm">` (and in `<meta name="_csrf">`).
- Start Smart-ID: `POST /auth/sid/web2app/init` (phone) or
  `POST /auth/sid/qr-code/init` (QR), body `_csrf=…`, answered with JSON
  `{"deviceLink": …}`.
- Poll: **GET** `/auth/sid/web2app/poll?sessionToken=…` (or `.../qr-code/poll`).
  POST is rejected with `403 Keelatud päring` and kills the session. QR mode
  returns `deviceLink: null` on the first poll; the link appears on the next one.
- Finish: `POST /auth/accept` with `_csrf`; the client then follows the OIDC
  redirect chain back to the portal, collecting `__Host-SESSION` and friends.
- Mobile-ID: `POST /auth/mid/init` with `_csrf`, `telephone_number` and `id_code`
  (both are validated server-side: a wrong isikukood is rejected with HTTP 400);
  poll `GET /auth/mid/poll` answers `{"name":"PENDING"|"COMPLETED"}` — the field
  is `name`, not `status`.
- Smart-ID Web2App is bound to the browser that started the flow: opening the
  universal link elsewhere ends in «Kasutaja tuvastamine ebaõnnestus» (user
  identification failed — different browser). That is why the broker defaults to
  Mobile-ID or QR.
- TARA production offers exactly three non-eIDAS methods, visible as forms on the
  login page: `/auth/sid/qr-code/init`, `/auth/sid/web2app/*`, `/auth/mid/init`.
  The notification-based Smart-ID flow that exists in the TARA-Login source
  (`POST /auth/sid/init` with `idCode`) is **disabled in production** — the route
  answers 404. So there is no "push to the Smart-ID app by personal code" method.
- Timeouts from the TARA spec: TARA session 30 min idle, authorization code 30 s,
  ID token 40 s. Measured for the health portal: a hard 29 min from login,
  no sliding renewal (see below).
- A warm TARA cookie does **not** silently re-authenticate a portal: replaying
  the service's start URL with a valid `govsso.ria.ee` jar still lands on
  `/auth/init` (the login page). Re-auth costs a new QR/PIN1 confirmation.

### Terviseportaal API (health)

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
**15 min**, also when called repeatedly — that is what `keepalive` does every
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
Full list and dates format: [LOG.md](LOG.md).

### Security

A stored session is a full read access to tax or health data. State lives in
`~/.local/state/tara-broker/` (`0700`, session files `0600`), never in the repo.
`TARA_BROKER_HOME` overrides the directory. Treat the machine as holding a live
bank-grade identity: no shared shells, no backups to public storage.

Automating these portals may violate their terms of use even though the traffic
is indistinguishable from a browser. Use it on your own accounts, at your own
risk, and keep it read-only.

### Tests

```bash
go test ./...                                    # offline unit tests
go test -tags probe -run TestDebugPollQR -v ./internal/tara   # live TARA probe
```

### Layout

```
main.go                  CLI
internal/tara/client.go  serialisable cookie jar + HTTP client
internal/tara/flow.go    TARA/Smart-ID state machine (begin → poll → accept)
internal/tara/services.go portal registry
internal/tara/store.go   sessions and pending logins on disk
internal/health/         Terviseportaal API client (endpoints, refresh, records)
internal/mcp/server.go   stdio MCP server
internal/serve/          self-refreshing QR page
docs/health-portal.md    measured endpoint map of the health portal
```

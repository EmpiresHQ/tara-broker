# tara-broker

**Lets your AI assistant read your data from Estonian state portals — after you log in to a portal with Smart-ID or Mobile-ID.**

Estonian state portals hold a lot of information about you. To see it you log in with Smart-ID or Mobile-ID, and a few minutes later the portal logs you out again.

An AI assistant cannot log in for you: it has no phone and no PIN. So it cannot look anything up there, however simple the question.

tara-broker closes that gap. **You** log in, on your own phone, as usual. tara-broker keeps that login alive and lets the assistants you choose **read** through it.

A login is always a login **to one portal**. The state login service is shared, but it does not hand out one pass for everything: every portal asks for its own confirmation on your phone and gives its own session. So you connect the portals you want one by one, and each stays connected on its own.

```mermaid
flowchart LR
    you["You<br/>phone with Smart-ID"]
    ai["Your AI assistants"]
    broker["tara-broker<br/>runs on your own computer"]
    portals["State portals"]
    you -- "log in to each portal<br/>you want to connect" --> broker
    ai -- "ask a question" --> broker
    broker -- "reads your data" --> portals
    broker -- "answer" --> ai
```

## The core and the plugins

This repository has two kinds of parts, and this page is about the first one.

- **The core** knows nothing about any particular portal. It does the things that are the same everywhere: logging in through the state login service, keeping the session alive, remembering who you may act for, deciding which assistant may read what, and writing the log.
- **A plugin** knows one portal: which pages to read there and how to turn them into short, useful answers. Each portal of a ministry or an agency is its own plugin, with its own page.

```mermaid
flowchart TB
    ai["AI assistants"]
    subgraph core["Core"]
        login["Login and session keeping"]
        access["Keys, permissions, log"]
    end
    subgraph plugins["Plugins: one per portal"]
        health["Health portal"]
        tax["Tax office (planned)"]
        more["..."]
    end
    ai --> access
    access --> health
    access --> tax
    health --> login
    tax --> login
    login --> portals["State portals"]
```

| Plugin | Portal | State | Page |
| --- | --- | --- | --- |
| `health` | Terviseportaal, `minu.terviseportaal.ee` | works | [services/health](services/health/README.md) |
| `emta` | e-MTA, the tax office | planned | — |

How a plugin and the core talk to each other, and how to add a portal: [docs/service-contract.md](docs/service-contract.md).

## What the core does

- **Logs you in to one portal at a time.** You choose a portal and confirm on your phone; that connects this portal and no other.
- **Keeps you logged in.** A portal session normally ends after some minutes. The core quietly extends each one, so you do not reach for your phone every time.
- **Gives assistants one simple way to ask.** An assistant sees which portals are connected and what can be read there, and asks; the answer is the useful part, not the whole page.
- **Knows who you may act for.** If a portal lets you see other people's data — your children's, for example — an assistant can be allowed to read for one of them, for you, or for several. You decide.

## Three commands, however many portals

An assistant talking to tara-broker sees **three commands**, and that number does not grow when portals are added:

| Command | What it answers |
| --- | --- |
| `list_services` | which portals are connected, and for whom this assistant may read |
| `describe_service` | what can be read on one portal: the plugin's own commands, with their arguments |
| `call` | run one of those commands, optionally for another person |

Everything specific to a portal is exported by its plugin and reached through `call`. The core does not list, name or know those commands; it only passes them on. Ten portals with twenty commands each are still three commands to the assistant, and it looks up the details only for the portal it needs.

```mermaid
sequenceDiagram
    participant A as AI assistant
    participant C as Core
    participant H as health plugin
    A->>C: list_services
    C-->>A: health (connected)
    A->>C: describe_service health
    C->>H: which commands do you export?
    C-->>A: appointments, prescriptions, ...
    A->>C: call health / appointments
    C->>H: run it
    H-->>C: result
    C-->>A: result
```

The owner's side is just as small: a web page to connect portals and hand out keys, and three commands in the terminal — `run`, `admin set-password`, `version`.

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
    You->>B: "Connect this portal"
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
    A->>B: a question, for example about your daughter
    B->>B: is this assistant allowed to read for her?
    B->>P: switch to her and check it worked
    B->>P: read what was asked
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

| Part of the core | State |
| --- | --- |
| Login through TARA with Smart-ID QR and Mobile-ID | works |
| Keeping a session alive | works |
| Acting for another person | works |
| Command-line tool and a local server for AI assistants (MCP) | works — this is the current version, described under [The current version](#the-current-version) |
| One always-running service with a web page for the owner, a key per assistant and the request log | designed, being built |
| Portals as separate plugins behind one contract | designed, being built |
| Three commands for assistants, plugin commands exported through them | designed, being built |

The diagrams above show the design the project is moving to. Today's version already logs in, keeps the session alive and reads; the keys per assistant, the owner's web page and the log come with the new service.

## Read more

| Document | What is in it |
| --- | --- |
| [docs/architecture.md](docs/architecture.md) | the design of the new service and the reasons behind it |
| [docs/diagrams.md](docs/diagrams.md) | detailed diagrams |
| [docs/service-contract.md](docs/service-contract.md) | the contract between the core and a plugin |
| [docs/plan/](docs/plan/README.md) | the development plan, task by task |
| [docs/actors.md](docs/actors.md) | acting for another person: design notes |
| [LOG.md](LOG.md) | measured facts, in order |

---

## The current version

The rest of this page is the technical reference for the core of the version that works today: a command-line tool and an MCP server on stdio. What it can read on a particular portal is on that plugin's page.

The whole e-state login chain funnels through one OIDC provider at
`tara.ria.ee`, which can be driven from plain HTTP: no browser, no contract with
SK ID Solutions, no QR-scanning when you are on a phone.

```
portal  ──302──▶  TARA /auth/init?login_challenge=…  ──▶  Smart-ID (QR | Web2App link)
   ▲                                                        │
   └────── 302 chain + session cookies ◀── /auth/accept ◀── poll COMPLETED
```

### Install

```bash
go install github.com/EmpiresHQ/tara-broker@latest
```

### Use

`<portal>` is a plugin name from the table above.

```bash
tara-broker services                      # portals + stored sessions
tara-broker login <portal> --mode qr      # desktop: prints a device link to render as QR
tara-broker login <portal> --mode mid --phone +3725555555 --id-code 3xxxxxxxxxx
tara-broker status                        # ping stored sessions
tara-broker get <portal> <url>            # one authenticated GET
tara-broker refresh <portal>              # extend the session, print the new expiry
tara-broker keepalive <portal> --every 10m    # keep the session alive indefinitely
tara-broker serve --port 8099             # self-refreshing QR page in a browser
tara-broker mcp                           # MCP server on stdio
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
tara-broker login <portal> --mode mid --phone +3725555555 --id-code 38001010000 --wait 120s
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

Core tools: `services`, `login`, `login_wait`, `session_status`, `http_get`,
`actors`, `act`. In this version every plugin command is also registered as a
tool of its own, next to the core ones — so the list grows with every portal.
That is exactly what the three commands above replace in the new service. The
plugin commands are listed on the plugin's page, not here. The `login` tool returns the device link and verification code; show both
to the human, then call `login_wait` to finish the flow and store the session.

#### Acting for someone else

Identity is agent context: the agent chooses who it is acting for and the broker
keeps that choice. `actors` lists everybody the session may represent (you,
children, later companies), `act` switches and remembers it.

```
actors                                                   # * marks the active actor
act   {"service": "<portal>", "actor": "<personal code>"}
```

Design notes: [docs/actors.md](docs/actors.md). Everything is read-only — there
is no tool that submits a form or moves money.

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
  ID token 40 s. How long a portal's own session lives is a fact about that portal: see the plugin's page.
- A warm TARA cookie does **not** silently re-authenticate a portal: replaying
  the service's start URL with a valid `govsso.ria.ee` jar still lands on
  `/auth/init` (the login page). Re-auth costs a new QR/PIN1 confirmation.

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
main.go                   CLI
internal/tara/client.go   serialisable cookie jar + HTTP client
internal/tara/flow.go     TARA/Smart-ID state machine (begin → poll → accept)
internal/tara/services.go portal registry
internal/tara/store.go    sessions and pending logins on disk
internal/mcp/server.go    stdio MCP server
internal/serve/           self-refreshing QR page
internal/health/          the health plugin's code today (see services/health)
```

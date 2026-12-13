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
| `health` | Terviseportaal, `minu.terviseportaal.ee` | being built | [services/health](services/health/README.md) |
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

The service described on this page is **being built**; there is nothing to install yet.

| Part of the core | State |
| --- | --- |
| Storage: sessions, people you may act for, keys, the log | done |
| The core: login through TARA, keeping a session alive, acting for another person | in progress |
| Three commands for assistants; plugin commands exported through them | planned |
| The owner's web page | planned |
| Packaging as one always-running service | planned |

An earlier command-line version proved the approach: it logged in with Smart-ID QR and Mobile-ID, kept the session alive and read the health portal, also for children. Its code was removed from this branch when the rebuild started; the last commit that contains it is `52c62b3` (directory `mvp/`).

## Read more

| Document | What is in it |
| --- | --- |
| [docs/architecture.md](docs/architecture.md) | the design of the new service and the reasons behind it |
| [docs/diagrams.md](docs/diagrams.md) | detailed diagrams |
| [docs/service-contract.md](docs/service-contract.md) | the contract between the core and a plugin |
| [docs/plan/](docs/plan/README.md) | the development plan, task by task |
| [docs/actors.md](docs/actors.md) | acting for another person: design notes |
| [LOG.md](LOG.md) | measured facts, in order |

## What is known about the state login (measured, not guessed)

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
  identification failed — different browser). That is why tara-broker offers
  Mobile-ID and QR only.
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

## Security

A stored session is full read access to someone's records. The service keeps its state in one database in a directory only its owner can open, never in the repository. Treat the machine as holding a live bank-grade identity: no shared shells, no backups to public storage.

Automating these portals may violate their terms of use even though the traffic is indistinguishable from a browser. Use it on your own accounts, at your own risk, and keep it read-only.

# tara-broker architecture: a singleton daemon

As of 13 December 2026.

## Summary

tara-broker becomes one long-lived process that is the sole owner of the sessions with Estonian state portals, keeps them refreshed and gives agents access to the data over MCP.

In the MVP the sessions live in files, and several independent processes read and refresh them. The portal keeps part of the session state on its side (the active person, the token expiry), so parallel processes break the session for each other. A singleton daemon removes the problem: one copy of the cookies in memory, one refresh loop, one call queue per service.

This document records the decisions taken on 13 December 2026. The existing code is a throwaway MVP: the daemon is written from scratch, and what carries over from the MVP is the measured facts about TARA and the portals, not the code structure. One portal works today — Terviseportaal (`health`); e-MTA (`emta`) is in progress.

## Starting point: a throwaway MVP

The MVP proved that the login chain of the Estonian state portals can be walked with plain HTTP, without a browser. Its code is not carried over; the facts measured against the live portals are. They are recorded in `LOG.md`, `docs/health-portal.md` and `docs/actors.md`.

| Measured fact | What it means for the architecture |
| --- | --- |
| The Terviseportaal token lives about 15 minutes (28 on one login); `GET /sso/refresh` extends it without the phone | A permanent background refresh is needed, at an interval well under 15 minutes |
| The active person (self or a child) is stored on the portal and shared by everyone who holds the cookies | A session must have one owner and one call queue |
| TARA re-signs the Smart-ID link on every poll; a static QR goes stale within a couple of seconds | The dashboard redraws the QR once a second from the live flow |
| Smart-ID Web2App is bound to the browser that started the login | From a server only QR and Mobile-ID work |
| TARA's status poll accepts GET only; a POST kills the login session | The login flow lives in the core and is not handed to services |
| A dead session answers 200 on HTML and 401 on the API | Liveness is decided by the API's HTTP status, not by a redirect |
| The portal lists family relations that cannot be switched to (it answers 404) | The list of identities and the right to switch are different things; a service reports both |

The MVP's structure does not fit a daemon for three reasons: several independent processes read the session from a shared file, the lock around switching the person only works inside one process, and both the core and the MCP server know about specific portals.

## Target layout

Everything runs in one process, `tara-brokerd`: services are compiled into the binary as Go packages, not started separately.

```mermaid
flowchart TB
    agents["Agents<br/>Claude Code, Codex, other MCP clients"]
    browser["Owner's browser<br/>Smart-ID confirmation by QR"]
    subgraph daemon["tara-brokerd: one process per machine"]
        router["router<br/>one MCP endpoint: list, describe, call<br/>agent tokens, call queue, audit"]
        dashboard["dashboard<br/>login, status, enabling services<br/>tokens, audit log"]
        health["services/health<br/>Terviseportaal"]
        emta["services/emta<br/>e-MTA, later"]
        core["tara, the core<br/>live sessions in memory, one refresh loop, login through TARA<br/>HTTP client only lets through GET to the service's domains"]
    end
    state[("State directory<br/>cookies, agent tokens, audit log")]
    portals["TARA and the portals<br/>tara.ria.ee, minu.terviseportaal.ee"]
    agents -- "MCP over HTTP, agent token" --> router
    browser -- "separate port, password" --> dashboard
    router --> health
    router --> emta
    health --> core
    emta --> core
    dashboard -- "login and status" --> core
    core -- "written when cookies change" --> state
    core -- "read only" --> portals
```

An agent talks to the router, the router calls a service's tool, and the service reaches the portal through a session the core owns. The dashboard works with the core directly and is not reachable by agents.

| Package | Responsible for | Depends on |
| --- | --- | --- |
| `tara` | The TARA, Smart-ID and Mobile-ID flow; live sessions; the refresh loop; storage; the HTTP client that forbids writes | nothing |
| `service` | The service contract | `tara` |
| `services/health`, `services/emta` | The portal client, its MCP tools, switching the identity | `tara`, `service` |
| `router` | MCP transport, meta-tools, agent tokens, audit | `service` |
| `dashboard` | The owner's web interface | `tara`, `service` |
| `cmd/tara-brokerd` | Assembles everything into a headless binary | everything |
| `cmd/tara-tray` | A Windows tray shell around the same daemon | everything |

Everything lives in one Go module. A new portal is added as a new package under `services/` and a rebuild; services are not loaded at runtime.

## The core

The core (`tara`) is the only owner of sessions: neither services, nor the router, nor the dashboard store cookies or reach a portal around it.

**Sessions.** One person, one session per service. Each session has one long-lived cookie jar and HTTP client in memory, and one lock. Every access to the portal (an agent's call, a refresh, a liveness check) takes that lock, so requests to one service run strictly one at a time.

**Storage.** The disk is only there to survive a restart: after every cookie change the core atomically rewrites the session file. The files are plain JSON in the state directory, readable by the owner only; there is no encryption.

**Refresh.** One loop walks the connected services and calls each one's refresh method; the service sets the interval. A session is refreshed indefinitely while its service is enabled, whether or not anyone uses it. After the machine wakes from sleep the refresh runs immediately instead of waiting for the next tick.

**Dead session.** If a refresh or a call is refused authorization, the service moves to "not connected". The daemon then does nothing on its own: it does not start a login, open the dashboard or send notifications. The state is visible in the dashboard, and an agent's call gets the error "service not connected".

**Login.** The TARA flow (Smart-ID QR or Mobile-ID) starts only on the owner's action in the dashboard. An unfinished login lives in the daemon's memory and is not written to disk.

The states of one service:

```mermaid
stateDiagram-v2
    [*] --> Disabled
    Disabled --> NotConnected: enabled in the dashboard
    NotConnected --> LoggingIn: owner presses connect
    LoggingIn --> Connected: confirmed on the phone
    LoggingIn --> NotConnected: timeout or error
    Connected --> Connected: refresh succeeds
    Connected --> NotConnected: refresh or call refused authorization
    Connected --> Disabled: disabled in the dashboard
    NotConnected --> Disabled: disabled in the dashboard
```

No transition out of `NotConnected` happens without the owner.

**Read only.** A session's HTTP client lets through GET only, and only to its own service's domains. A service declares exceptions as an explicit list; Terviseportaal has one — `PUT /api/auth/current-user` to switch the person. The ban sits in the core, so the author of a new service cannot submit a form by accident.

**Single instance.** On start the daemon takes its port and a lock file in the state directory. A second instance on the same machine refuses to start. This does not protect against two copies of the directory on different machines.

## Service contract and acting for someone else

A service is a Go package that describes one portal and registers with the daemon at build time. The core knows nothing about specific portals.

| What a service provides | Why |
| --- | --- |
| Name, title, list of domains | Registration, the dashboard, the boundary for the HTTP client |
| Login description: start URL and the steps before and after TARA | The core walks the TARA flow, the service adds its own intermediate steps |
| Session refresh and its interval | The refresh loop |
| Liveness check | The "connected / not connected" status |
| List of allowed requests other than GET | The write ban in the core |
| Tools: name, argument schema, handler | The router gathers them into the shared MCP endpoint |
| Identities: the list, a "can be switched to" flag, a "run as identity" method | Working for a child or a company; an optional part |

### Acting for someone else

One session can represent several identities: the owner, their children and, in e-MTA, their companies. There are no "one session per identity" sessions: a service's single session serves all identities.

- **The identity is named explicitly in every call** with the `as` parameter. Without it the call runs as the owner. There is no remembered choice, neither per agent nor per service.
- **The identity is set before the call.** The daemon remembers which identity the session is on. Under the session lock it compares the wanted identity with the current one and switches only when they differ. It does not switch back afterwards, so a failed restore cannot leave the session stuck on someone else.
- **How to switch is the service's business.** Terviseportaal changes the person with a separate request for the whole session; e-MTA, by preliminary data, carries the company code in the request itself. The contract therefore describes "run this call as identity X", not "switch the session".
- **The list of identities is not the list of permissions.** A service marks the identities the portal refuses to switch to, and the daemon rejects such a call before touching the portal.

One call as another identity, end to end:

```mermaid
sequenceDiagram
    participant A as Agent
    participant R as router
    participant S as service
    participant C as core (session)
    participant P as Portal
    A->>R: call(service, tool, args, as)
    R->>R: check token: service and identity allowed
    R->>S: run tool as identity
    S->>C: take the session lock
    alt wanted identity differs from the current one
        C->>P: switch identity
        P-->>C: 200
    end
    C->>P: GET data
    P-->>C: response
    C-->>S: body, lock released
    S-->>R: result
    R->>R: audit record without the body
    R-->>A: result
```

## MCP router

Agents see one MCP endpoint with three meta-tools; the services' tools are not put into the shared tool list.

| Meta-tool | What it does |
| --- | --- |
| list services | The services the token may use, their status and the identities that can be read as |
| describe service | The service's tools with full argument schemas |
| call | Service, tool, arguments and the optional identity `as` |

An agent does not see tool schemas up front, so the description returns them in full, and a call error names the wrong argument and the expected format. There are no login tools in MCP.

**Transport.** MCP over HTTP (Streamable HTTP) on a private-network address. The daemon has no public address. For clients that only speak stdio there is a thin proxy command that forwards requests to the daemon and holds no sessions itself.

**Clients.** Agents that run inside the private network are supported: Claude Code, Codex and other local MCP clients. ChatGPT is not supported: its connectors call the MCP server from OpenAI's cloud, which would need a public address.

**Tokens.** Each agent gets its own token, issued in the dashboard. A token lists the allowed services, the allowed identities and a separate right to a raw GET of an arbitrary URL within the service's domain. Tokens are revoked one by one; a token does not open the dashboard.

**Audit.** Every call writes a record: time, agent, service, tool, identity, outcome. Response bodies do not go into the log, so that it does not accumulate a copy of medical and tax data. The log is visible in the dashboard.

**Timeout.** A call holds the session lock, and the refresh waits behind it. The call timeout is therefore well under the service's refresh interval.

## Dashboard

The dashboard is the only place where the owner controls the daemon; agents cannot reach it. It listens on a port separate from MCP and requires an admin password.

| Function | Behaviour |
| --- | --- |
| Service list | Every service built into the binary; each can be enabled and disabled. A portal that is not in the binary cannot be added. |
| Status | "Connected" with the time of the last refresh, or "not connected". There is no other signal of a dead session. |
| Login | The owner presses "connect"; the dashboard shows the Smart-ID QR, redrawing it once a second, or the Mobile-ID control code. After confirmation on the phone the session is bound to the service. |
| Agent tokens | Issue with rights per service and identity, revoke. |
| Audit log | Who called which tool and as whom. |

The dashboard starts nothing on its own: a login begins only on a click, and there is no background QR kept warm.

Connecting a service with Smart-ID:

```mermaid
sequenceDiagram
    actor O as Owner
    participant D as dashboard
    participant C as core
    participant T as TARA
    participant P as Portal
    O->>D: press connect
    D->>C: begin login
    C->>P: open the start URL
    P-->>C: redirect to TARA
    C->>T: start Smart-ID (QR)
    loop once a second until confirmed
        C->>T: GET poll
        T-->>C: status and a re-signed link
        D-->>O: fresh QR
    end
    O->>O: scan the QR, confirm with PIN1 on the phone
    C->>T: accept
    T-->>C: redirect chain back to the portal
    C->>P: follow the redirects, collect cookies
    C->>C: store the session, start refreshing
    D-->>O: connected
```

## Running it

The same daemon runs on Linux as a systemd service and on Windows as a tray application.

|  | Linux | Windows |
| --- | --- | --- |
| Form | headless binary `tara-brokerd` | application `tara-tray` with the daemon inside |
| Start | systemd unit, comes back by itself after a reboot | by hand, by the owner |
| Control | dashboard | tray menu: "open dashboard" and "quit"; everything else in the dashboard |
| State directory | in the home directory, owner-only permissions | in the user profile, protected by the profile's ACL |
| Session lifetime | indefinite while the machine runs | while the application is open and the machine is awake |

Shared code does not rely on the features of one system: no `flock`, no unix sockets, no reliance on `0600` permissions. The tray code lives in its own package and does not go into the server build.

On Windows a portal token survives a pause of at most 15 minutes. After the application is closed or the machine sleeps for long, services will be "not connected" and the owner logs in again through the dashboard. A Docker image is secondary packaging of the Linux binary and is not designed separately.

## Decisions

All decisions were taken by the project owner on 13 December 2026; the right-hand column is the price paid for each.

| Topic | Decision | Price |
| --- | --- | --- |
| Service boundary | One binary, services are Go packages | A new portal needs a rebuild |
| Identities | One person; other identities through representation | A second adult needs their own daemon |
| Sessions | One per service, calls queued | No parallel requests to one portal |
| Switching identity | Set before the call, not restored | On the portal the session stays on the last identity |
| Choosing identity | Explicit `as` in every call | The agent repeats the parameter |
| MCP | One endpoint, three meta-tools | The agent does not see service tools in the list and asks for the description first |
| Network | Private only, no public address | ChatGPT cannot connect |
| Agent access | A token per agent with rights per service and identity | Tokens have to be issued and revoked |
| Dashboard | Separate port, admin password | One more secret |
| Login | From the dashboard only, on the owner's click | An agent cannot restore a session itself |
| Dead session | Status in the dashboard, an error to the agent; the daemon does nothing on its own | The owner learns of a dead session only by opening the dashboard or from an agent |
| Read only | Ban in the core's HTTP client, exceptions declared by the service | Actions on the portals (booking a doctor, filing a return) are impossible |
| Refresh | Indefinite while the service is enabled | A forgotten session lives until it is switched off by hand |
| Storage | Plain files readable by the owner only | Access to the disk or a backup equals access to the sessions |
| Audit | A call log without response bodies | The log cannot show what exactly an agent read |
| Platforms | Linux under systemd and Windows in the tray | Shared code without single-OS features; two launch shells |
| Fate of the MVP | The code is not carried over, the daemon is written from scratch | The health tools are written a second time |

## What the daemon does not have compared with the MVP

Someone who used the MVP will not find six familiar things in the daemon.

| In the MVP | In the daemon |
| --- | --- |
| MCP tools `login` and `login_wait` | Login in the dashboard only |
| Tools `act`, `health_switch` and the file with the remembered identity | The `as` parameter in every call |
| `health_refresh`, which an agent calls before a batch of requests | The daemon refreshes; the agent does not know about it |
| 23 tools in the shared MCP list | Three meta-tools |
| A `tara-broker mcp` process per agent and the `tara-keepalive` unit | One daemon; the stdio command remains only as a proxy to it |
| A raw `http_get` of any URL for everyone | The service's domains only, and only with a separate right in the token |

## Risks and what is not verified

The main risk: the service contract is designed from a single working portal.

| Risk | Consequence | What we do about it |
| --- | --- | --- |
| A contract from one example | e-MTA will not fit: its login and its way of switching identity are different | Switching identity and the login steps are service methods, not core knowledge; the contract is revisited when e-MTA is connected |
| A dead session without notifications | An agent's background task fails and the owner finds out later | Accepted knowingly; the error tells the agent plainly "service not connected, log in through the dashboard" |
| A slow call holds the session lock | The refresh is late and the token expires | The call timeout is shorter than the refresh interval |
| Agents work worse with tools that are not in the list | Extra calls, argument mistakes | Full schemas in the service description and hints in call errors |
| A perpetual session in a plain file | A copy of the state directory gives access to medical data | Accepted knowingly; the recommendation is to exclude the directory from backups |

Two facts about the portals are not measured, and the contract depends on them:

- **Whether Terviseportaal resets the active person by itself**, for example on refresh. If it does, the daemon's memory of the current identity will be wrong, and every call will need a check against the portal first — one extra request.
- **Whether one Smart-ID confirmation covers several portals.** If not, each service is connected by its own login; on Windows that is one confirmation per service after every start of the application.

ChatGPT's requirements for MCP servers are written from memory and were not checked against OpenAI's documentation; this does not affect the "no public address" decision.

## Order of work

First the whole daemon on one portal (Terviseportaal), then e-MTA as the first service written against the finished contract.

1. The two measurements on a live session from the risks section: the reset of the active person, and one login for several portals.
2. The core: the TARA flow, in-memory sessions with a lock, storage, the refresh loop, the HTTP client with the write ban, the single-instance guard.
3. The service contract and the `health` service with its tools and calls as an identity.
4. The router: MCP over HTTP, three meta-tools, agent tokens, audit, the stdio proxy.
5. The dashboard: status, login by QR and Mobile-ID, enabling services, tokens, the log.
6. Running on Linux under systemd; the MVP processes on that machine are switched off at the same moment, otherwise they share the session with the daemon.
7. The tray shell for Windows.
8. The `emta` service: reconnaissance of the login and of switching the company, then the package against the contract; this is also where the contract is checked against a second portal.

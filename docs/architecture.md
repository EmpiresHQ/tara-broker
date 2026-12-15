# tara-broker architecture: a singleton daemon

As of 13 December 2026. Revised the same day after three rounds of external design review; the changes they caused are listed in [Review outcome](#review-outcome).

## Summary

tara-broker becomes one long-lived process that is the sole owner of the sessions with Estonian state portals, keeps them refreshed and gives agents access to the data over MCP.

In the MVP the sessions live in files, and several independent processes read and refresh them. The portal keeps part of the session state on its side (the active person, the token expiry), so parallel processes break the session for each other. A singleton daemon removes the problem: one copy of the cookies in memory, one scheduler per service, and one SQLite database for everything that has to survive a restart.

This document records the decisions taken on 13 December 2026. The existing code is a throwaway MVP: the daemon is written from scratch, and what carries over from the MVP is the measured facts about TARA and the portals, not the code structure. One portal works today — Terviseportaal (`health`); e-MTA (`emta`) is in progress.

## Starting point: a throwaway MVP

The MVP proved that the login chain of the Estonian state portals can be walked with plain HTTP, without a browser. Its code is not carried over; the facts measured against the live portals are. They are recorded in `LOG.md`, `docs/health-portal.md` and `docs/actors.md`.

| Measured fact | What it means for the architecture |
| --- | --- |
| The Terviseportaal token lives about 15 minutes (28 on one login); `GET /sso/refresh` extends it without the phone | A permanent background refresh is needed, scheduled against the token's real expiry |
| The Terviseportaal login chain passes through `govsso.ria.ee` as well as `tara.ria.ee` | Both are login hosts the core knows; neither is a host for data |
| The active person (self or a child) is stored on the portal and shared by everyone who holds the cookies | A session must have one owner and one operation queue |
| TARA re-signs the Smart-ID link on every poll; a static QR goes stale within a couple of seconds | The dashboard redraws the QR once a second from the live flow |
| Smart-ID Web2App is bound to the browser that started the login | From a server only QR and Mobile-ID work |
| TARA's status poll accepts GET only; a POST kills the login session | The login flow lives in the core and is not handed to services |
| A dead session answers 200 on HTML and 401 or 403 on the API | Liveness is decided by the API's HTTP status, not by a redirect |
| The portal lists family relations that cannot be switched to (it answers 404) | The list of identities and the right to switch are different things; a service reports both |
| `GET /sso/refresh` and `GET /sso/login` change state although they are GETs | "GET only" is not the same as "read only"; allowed operations are listed by path |

The MVP's structure does not fit a daemon for three reasons: several independent processes read the session from a shared file, the lock around switching the person only works inside one process, and both the core and the MCP server know about specific portals.

## Target layout

Everything runs in one process, `tara-brokerd`: services are compiled into the binary as Go packages, not started separately.

```mermaid
flowchart TB
    agents["Agents<br/>Claude Code, Codex, other MCP clients"]
    browser["Owner's browser<br/>Smart-ID confirmation by QR"]
    subgraph daemon["tara-brokerd: one process per OS user"]
        router["router<br/>one MCP endpoint: list, describe, call<br/>agent tokens, grants, audit"]
        dashboard["dashboard<br/>login, status, enabling services<br/>tokens, audit log"]
        health["services/health<br/>Terviseportaal"]
        emta["services/emta<br/>e-MTA, later"]
        core["tara, the core<br/>live sessions in memory, per-service scheduler, login through TARA<br/>HTTP client only lets through endpoints a service declared"]
        store["store<br/>SQLite"]
    end
    db[("One SQLite database<br/>sessions, principals, actors, grants, token hashes, audit")]
    portals["TARA, GovSSO and the portals<br/>tara.ria.ee, govsso.ria.ee, minu.terviseportaal.ee"]
    agents -- "MCP over HTTP on localhost or Tailscale, agent token" --> router
    browser -- "localhost or Tailscale, password" --> dashboard
    router --> health
    router --> emta
    health --> core
    emta --> core
    dashboard -- "login and status" --> core
    router --> store
    dashboard --> store
    core --> store
    store --> db
    core -- "declared endpoints only" --> portals
```

An agent talks to the router, the router calls a service's tool, and the service reaches the portal through a session the core owns. The dashboard works with the core directly and is not reachable by agents.

| Package | Responsible for | Depends on |
| --- | --- | --- |
| `tara` | The TARA, Smart-ID and Mobile-ID flow; live sessions; the per-service scheduler; the HTTP client that enforces declared endpoints. Declares the interfaces it calls on a service — these interfaces are the service contract seen from below | `store` |
| `store` | The SQLite database: schema, migrations, transactions | nothing |
| `service` | The service contract and the registry of built-in services; implements the interfaces `tara` declares | `tara` |
| `services/health`, `services/emta` | The portal client, its MCP tools, acting as an identity | `tara`, `service` |
| `router` | MCP transport, meta-tools, agent tokens and grants, audit | `service`, `store` |
| `dashboard` | The owner's web interface | `tara`, `service`, `store` |
| `daemon` | The one public entry point (a public package, not under `internal/`): `Run(ctx, config)` starts the store, the listeners and the core, reports readiness and the listener addresses, and shuts down in order when the context ends | everything above |
| `cmd/tara-brokerd` | The headless binary: reads configuration, calls `daemon.Run` | `daemon` |

All of the above is one Go module, the daemon. A Windows application is planned as a separate module but is deferred and not designed here; see [Running it](#running-it). The interfaces the core calls are declared in `tara`, so the core never imports `service` and there is no import cycle. A new portal is added as a new package under `services/` and a rebuild; services are not loaded at runtime.

## The core

The core (`tara`) is the only owner of sessions: neither services, nor the router, nor the dashboard hold cookies or reach a portal around it.

**Sessions.** One person, one session per service. A live session is one object in memory with its own cookie jar and HTTP client; a new login or a recovery creates a new object with a fresh jar, never reuses the old one. Each service has one mutex and an in-memory **generation** counter that moves whenever the session is replaced, disabled or discarded. Anything that finishes later than it started — a refresh, a recovery, a login — publishes by compare-and-swap under that mutex: take the mutex, compare the generation with the one the work started under, and only if it matches write to the database and swap the in-memory session, all before releasing. Disable takes the same mutex. A stale completion fails the comparison and is dropped; whatever cookies it received landed in a jar that nobody uses any more. The generation is not stored: there is one process and one database connection, so the mutex is the whole guarantee. Two things are tracked separately and never confused:

- the **principal** — the person who authenticated with Smart-ID; read from the portal right after login, before any switch, and stored with the session in the same transaction;
- the **active subject** — whoever the portal currently resolves the session to (the principal, a child, a company); mutable server-side state, never trusted from disk.

**Operations.** All work on a session — an agent's call, a refresh, a liveness check, identity discovery — goes through one per-service scheduler as an **operation**. An operation holds the session exclusively from start to finish: revalidating authorization, establishing the identity, every HTTP request it makes and collecting the result. A tool that makes seven portal requests is one operation, so the subject cannot change between its requests. The handler receives an operation-scoped client that is already inside the lock; the client does not lock again and is unusable once the operation returns.

**Active subject.** The daemon never releases data on the strength of its memory of who the session is on. How it makes sure depends on one measurement that is done before anything is built: whether Terviseportaal's data endpoints refuse a request whose `x-upp-personal-code` differs from the active subject.

- **If they refuse**, every read verifies itself. The service sends the wanted identity's code; a mismatch comes back as a refusal, the core establishes the identity and repeats the read. The remembered subject is only a hint that saves a request, and a switch that was applied late is harmless.
- **If they do not** (and until it is measured), every operation starts by reading the current identity from the portal, switches if it is not the wanted one, and reads it again. After an ambiguous switch the session is flagged **unsettled**: until the flag clears, an operation also reads the identity at its end and its result is thrown away on a mismatch. The flag is stored with its timestamp, so a restart does not erase it, and clears after a fixed interval. That interval is a chosen constant, not a measured bound — a late switch can be observed but never ruled out — which is why the first variant is preferred if the portal allows it.

What a switch request's answer means:

| Answer to the switch | Subject afterwards | Outcome of the call |
| --- | --- | --- |
| 200 | read back and verified | continues |
| 404 | unchanged, read back to confirm | actor denied |
| 400, 406, 415 | unchanged, read back to confirm | protocol failure |
| 401, or 403 with expiry confirmed | — | session expired |
| 5xx, timeout, broken connection | ambiguous | fails without data; session flagged unsettled in the second variant |

Establishing an identity runs on its own short timeout, detached from the caller, the operation deadline and shutdown, so that none of them can cut a switch in half and manufacture an ambiguous one. A switch is not started unless its whole budget fits before the refresh reserve. The session is never switched back afterwards. Refresh and liveness do not depend on the subject and keep running while a session is unsettled.

**Storage.** Everything that must survive a restart lives in one SQLite database in the state directory; nothing is kept in loose files. See [Storage](#storage).

**Refresh.** Each service has its own worker, so a busy e-MTA session cannot delay a Terviseportaal refresh. A refresh is scheduled against the session's verified expiry with a safety margin, not on a fixed tick. Maintenance does not wait in the agent queue: it has its own slot and runs next. Because a running operation cannot be interrupted safely, every operation gets a hard deadline when it starts — the verified expiry minus the reserve kept for the refresh — and that deadline is carried into every data request it makes; an operation that would not fit is refused instead of started. The agent queue is bounded. A caller that gives up removes its call from the queue; an operation that is already running finishes and its result is dropped. Inside an operation only requests the service marked as safe to repeat are retried; a switch never is. A refresh returns the newly verified expiry; a 200 with an empty body is not proof by itself. `/sso/refresh` is measured to be idempotent, so a failed refresh is simply retried. A session is refreshed indefinitely while its service is enabled, whether or not anyone uses it.

**Outcomes.** A service classifies every portal answer as one of: session expired, actor denied, resource denied, transient failure (including transport errors with no HTTP answer), rate limited, protocol failure. Expiry has to be confirmed by the service's liveness check before it counts: for Terviseportaal that is a 401 from `/sso/token-info`. A 403 from an API endpoint alone is "resource denied" until that check says otherwise, because the portal also answers 403 for data a representative may not see. Only confirmed expiry, or a session the daemon discarded itself, moves the service to "not connected". Transient failures are retried with bounded backoff for as long as the token is still valid.

**Recovery.** The listeners open first; recovery then runs in the background, per service, so the dashboard shows "recovering" and can disable a service while it happens. It runs on start and when the daemon notices that time has jumped — a timer that fires much later than it was set for means the machine slept or the clock moved; no platform-specific wake detection is needed. For each enabled service with a stored session: if the stored expiry has already passed, the service goes straight to "not connected (expired)". Otherwise the session is loaded into a fresh session object and checked for liveness and remaining expiry, and a refresh is scheduled. Transport errors — no network yet after a reboot — are retried until the stored expiry passes and never cause a session to be discarded. Only confirmed expiry or stored credentials that cannot be parsed end recovery in "not connected". The principal is taken from the database, where it was written together with the cookies; it is not re-derived from the session's current subject.

**Dead session.** When a session is confirmed expired or was discarded, the service moves to "not connected" with a reason. The daemon then does nothing on its own: it does not start a login, open the dashboard or send notifications. The state is visible in the dashboard, and an agent's call gets the error "service not connected".

**Login.** The TARA flow (Smart-ID QR or Mobile-ID) starts only on the owner's action in the dashboard. There is at most one login attempt per service at a time; starting another cancels the first. An attempt has its own unique ID and temporary cookie jar and lives in memory only; it publishes under the service mutex and only if its ID is still the current attempt, so a cancelled attempt that finishes late changes nothing. A single poller in the daemon serves every dashboard tab watching the attempt. The session is published, and the service becomes "connected", only after all of this succeeded: TARA accept, the redirect chain back to the portal, any service-specific exchange, an authenticated API request, identification of the principal, and the write to the database. Confirmation on the phone alone is not completion. Grants are bound to a principal: if the owner logs in as a different person, the old grants simply stop matching and give access to nothing, and the dashboard shows who the service is now connected as. TARA's and GovSSO's own cookies are discarded once the portal session exists. The dashboard does not remember the phone number or personal code typed for Mobile-ID.

**Read only.** The session's HTTP client lets through only what was declared, and the rule differs for data and for login.

*Data and maintenance.* A service declares its endpoints: exact HTTPS origin, method, path pattern, allowed parameters, and two properties — whether an agent may address it and whether it changes state. `GET /api/auth/current-user` is both the identity check and an agent-visible read, so one endpoint can serve several purposes; `/sso/refresh` and the switch are state-changing and not addressable by an agent. An agent's call can cause a switch only as a side effect of `as`, and only to an identity its token is granted. Requests are assembled by the daemon from a declared pattern and argument values: each value is encoded into exactly one path segment or one parameter, so a value may contain `/` or `+` (Terviseportaal's document ids are base64) but cannot change the shape of the path. Duplicate parameters are rejected. Redirects are not followed on these requests at all: the measured API never redirects, and a 3xx is a protocol failure. Parameters that select an identity (a company code in e-MTA) are generated by the service from the verified identity, never taken from the caller.

*Login.* Redirect hops carry URLs issued by the server (`login_challenge`, `code`, `state`), so they cannot be assembled from declared parts. The login flow follows redirects by hand, one hop at a time, and checks only the host of each hop against an allow-list: the core's hosts (`tara.ria.ee`, `govsso.ria.ee`) plus the hosts the service declared for its own login steps. HTTPS only, with a limit on the number of hops. Login requests are never reachable from an agent.

**Single instance.** The database is the single-instance guard. On start, before any listener opens, the daemon opens exactly one physical connection and holds it for the life of the process (one pinned connection, not a pool that may silently reopen it), puts it in exclusive locking mode, performs a write so that the lock is really taken, and checks that it holds it; a second daemon fails at this step and exits. All database access goes through that connection, and losing it is fatal. The lock belongs to the operating system's file handle, so it disappears when the process dies and a crash leaves nothing stale behind. No transaction is kept open to hold it. The scope is one database, in practice one OS user; this does not protect against copies of the database on different machines.

The states of one service:

```mermaid
stateDiagram-v2
    [*] --> Disabled
    Disabled --> NotConnected: enabled, no stored session
    Disabled --> Recovering: enabled, stored session
    Recovering --> Connected: session alive
    Recovering --> NotConnected: expired, or stored session unreadable
    Recovering --> Disabled: disabled in the dashboard
    NotConnected --> LoggingIn: owner presses connect
    LoggingIn --> Connected: login fully verified and stored
    LoggingIn --> NotConnected: timeout, error or cancel
    LoggingIn --> Disabled: disabled in the dashboard
    Connected --> Connected: refresh verified
    Connected --> Recovering: daemon restart or time jump
    Connected --> NotConnected: expiry confirmed
    Connected --> Disabled: disabled in the dashboard
    NotConnected --> Disabled: disabled in the dashboard
```

No transition out of `NotConnected` happens without the owner, and a service can be disabled from every state. `NotConnected` carries a reason (never connected, expired, unreadable) that the dashboard shows. Disabling a service moves its generation, cancels queued operations and any login attempt, and deletes the stored session; the principal, the actor cache and the grants stay, so enabling it again needs only a login.

## Storage

One SQLite database holds all persistent state. A pure-Go driver is used so that the Windows build needs no C toolchain.

| Data | What is stored | Notes |
| --- | --- | --- |
| Services | Enabled flag | |
| Sessions | Cookies with their full attributes (host-only scope, path, Secure, expiry), the session's user agent, service-specific credentials | Only what the portal needs after login; TARA's cookies are not kept |
| Session lifecycle | Verified expiry, last successful refresh, the "unsettled since" timestamp if set | Written on every refresh, even when no cookie changed |
| Principals | The authenticated person per service | Separate from the active subject, which is never trusted from disk |
| Actors | The identities a service reported, with the "can be acted as" state and when it was last confirmed | A cache; rebuilt from the portal |
| Grants | Which token may use which service, as which actors, with or without raw reads; bound to a principal | |
| Agent tokens | A hash of each token, its label, creation and revocation time | The token itself is shown once at creation and not stored |
| Admin credential | A password hash | |
| Audit log | One row per call, per denial of an authenticated agent and per administrative change | No response bodies; bounded by age and by size |

Every change is a transaction, which gives atomic writes on Linux and Windows alike — the temporary-file-and-rename approach is not atomic on Windows. The schema is versioned and migrated on start. The database is not encrypted: whoever can read the file or a backup of it holds the portal sessions.

Rules the rest of the design relies on:

- **The whole state directory is protected, not just the database file.** SQLite keeps a journal next to the database. The daemon creates the directory with owner-only access, refuses to start if an existing directory is more open than that, and keeps temporary storage in memory. Rollback-journal mode is used; with a single connection WAL brings nothing. `secure_delete` is on, so a deleted session does not linger in free pages.
- **Transactions are short and never span portal I/O.** There is one connection, so a transaction that waited for a portal answer would stall every service. Dashboard queries over the audit log are paged, and retention cleanup runs in small batches.
- **The jar is saved when it changes**, under the service mutex, and the lifecycle row on every refresh.
- **Audit is written in two steps.** An admission row is committed before the portal is touched and finalized with the outcome before the result is returned. A row left unfinished by a crash is marked "interrupted" on the next start. An administrative change and its audit row are committed in one transaction.
- **One policy for storage failure.** The database is one local file, so its failures come together. If any write fails, the daemon enters "storage failed": it admits no agent calls and returns no results, keeps the live sessions refreshed in memory, shows the state in the dashboard and retries. It leaves the state when a write succeeds.
- **A revocation or a disable is committed before it is acknowledged.**

## Service contract and acting for someone else

A service is a Go package that describes one portal and registers with the daemon at build time. The core knows nothing about specific portals.

| What a service provides | Why |
| --- | --- |
| Name, title | Registration, the dashboard |
| Declared endpoints: origin, method, path pattern, parameters, agent-addressable or not, state-changing or not; the hosts of its own login steps | The boundary the HTTP client enforces |
| Login description: start URL and the steps before and after TARA | The core walks the TARA flow, the service adds its own steps |
| Login completion: verify authentication; return the principal, the credentials to keep and the expiry | The session is published only after this |
| Refresh: returns the verified expiry and retry information | The scheduler |
| Liveness check, which is also what confirms expiry | Recovery, status, telling an expired session from a refused resource |
| Outcome classification of portal answers | Telling an expired session from a refused actor or a malformed request |
| Request construction: headers that depend on the subject, exact media types, where credentials go | Terviseportaal needs `x-upp-personal-code` and vendor media types; these are service knowledge |
| Tools: name, description, argument schema, output schema, handler. A tool returns a projected, typed result, not the portal's raw JSON | The router gathers them into the shared MCP endpoint |
| Identities: list them, establish one and verify it, say what the answer to a switch means, report whether each can be acted as | Working for a child or a company; an optional part |
| Raw read: the path patterns an agent may fetch directly, if any | Off unless the service can enforce both read-only and the actor on those paths |

### Acting for someone else

One session can represent several identities: the owner, their children and, in e-MTA, their companies. There are no "one session per identity" sessions: a service's single session serves all identities.

- **The identity is given per call** with the optional `as` parameter. When it is omitted the call runs as the principal. There is no remembered choice, neither per agent nor per service.
- **The identity is made sure of for every call.** See "Active subject" above. It is not switched back afterwards.
- **How to act as an identity is the service's business.** Terviseportaal changes the person with a separate request for the whole session; e-MTA, by preliminary data, carries the company code in the request itself. The contract therefore describes "run this operation as identity X", not "switch the session".
- **Discovery runs as the principal.** Terviseportaal's list of representatives is relative to the active subject, so the daemon first establishes the principal, then reads the list.
- **A token sees only its own actors.** The "list services" meta-tool returns the identities the token is granted, not the whole family.
- **A grant covers what the portal returns about that actor.** Records of a child can name the child's other parent or a doctor; a token granted the child receives them as part of the record. The daemon does not redact third parties inside portal data, and this holds equally for composite tools and raw reads. A token that must not learn who the relatives are should not be granted that actor.
- **"Can be acted as" has three values: yes, no, unknown.** A new relation starts as unknown and a switch may be attempted. A verified switch makes it yes. A refusal makes it no only when the switch was attempted from the verified principal — a refusal while the session was on someone else (child to child, say) proves nothing about the relation and leaves it unknown. A no stays no and is not retried on every call; it is re-examined when the owner asks for a rediscovery in the dashboard. The cache is keyed by principal, so reconnecting as another person starts empty.

One call as another identity, end to end:

```mermaid
sequenceDiagram
    participant A as Agent
    participant R as router
    participant S as service
    participant C as core (session)
    participant P as Portal
    A->>R: call(service, tool, args, as)
    R->>R: authenticate the token
    R->>C: enqueue operation
    C->>C: start operation, take the session
    C->>R: recheck grant
    R->>R: commit the audit admission row
    alt subject is not the wanted identity
        C->>P: switch identity (own timeout, not cancellable)
        C->>P: read current identity
        P-->>C: verified identity
    end
    C->>S: run tool with the operation-scoped client
    S->>P: declared reads, no redirects
    P-->>S: responses
    S-->>C: projected result
    C->>C: end operation, release the session
    C-->>R: result
    R->>R: finalize the audit row, no body
    R-->>A: result
```

## MCP router

Agents see one MCP endpoint with three meta-tools; the services' tools are not put into the shared tool list.

| Meta-tool | What it does |
| --- | --- |
| list services | The services the token may use, their status and the identities the token may act as |
| describe service | The service's tools with descriptions, full argument schemas and output schemas |
| call | Service, tool, arguments and the optional identity `as` |

An agent does not see tool schemas up front, so the description returns them in full. Unknown arguments are rejected, including identity fields the MVP used (`person`, `id_code`). There are no login tools in MCP.

**Transport.** MCP over HTTP (Streamable HTTP). The listener binds to localhost by default. An owner whose agents run on other machines may bind it to the machine's Tailscale address instead; that is the owner's choice and the owner's setup, and the daemon offers nothing beyond the bind address for it. Tailscale already encrypts and authenticates the network, so the daemon terminates no TLS and needs no certificates; it has no public address. The three meta-tools are plain request and response, so the endpoint is stateless: there are no transport sessions to bind or expire, and every request is authenticated by its token. The `Origin` header is validated independently of the token, as the Streamable HTTP specification requires. Claude Code and Codex both speak Streamable HTTP, so a stdio proxy is not built now.

**Clients.** Agents that run inside the private network are supported: Claude Code, Codex and other local MCP clients. ChatGPT is not supported: its connectors call the MCP server from OpenAI's cloud, which would need a public address.

**Tokens and grants.** Each agent gets its own high-entropy token, issued in the dashboard and shown once; the database keeps only its hash. A grant names a service, the actors the token may act as and whether raw reads are allowed, and is bound to the service's principal. Authorization is checked twice: when the call arrives and again when its operation starts, against the current grants — a call that was queued before a revocation does not run, and disabling or replacing a session cancels its queue. A result that is already in flight when a token is revoked is still delivered.

**Results.** Tools return projected, typed output — the fields an agent needs, not the portal's raw JSON — and the size limit applies to that. A 90 KB health certificate is therefore returned as its meaningful fields, not as a cut-off document. Where a result is a list that still exceeds the limit, it is returned bounded with an explicit "incomplete" marker and a way to ask for the next part. Errors are stable, machine-readable codes: not connected, denied, actor refused, queue full, timeout, upstream failure, storage failed.

**Audit.** Every call, every denial of an authenticated agent and every administrative change writes a row: time, agent, service, tool, requested identity, verified identity, outcome code. Requests without a valid token are only counted in memory, so another host on the tailnet cannot grow the database. The row is admitted before the portal is touched and finalized before the result is returned (see [Storage](#storage)). Outcomes are structured codes, never the portal's error text. Response bodies are not stored, and the log is bounded by age and by size.

**Trust boundary.** Tokens and grants govern agents that reach the data through the router. They are not a defence against a process that runs under the owner's OS account and can read the database file directly; such a process is trusted by definition. Isolating agents from the daemon's files is outside this design.

## Dashboard

The dashboard is the only place where the owner controls the daemon; agents cannot reach it.

| Function | Behaviour |
| --- | --- |
| Service list | Every service built into the binary; each can be enabled and disabled. A portal that is not in the binary cannot be added. |
| Status | "Connected" with the verified expiry and last refresh, "recovering", or "not connected". There is no other signal of a dead session. |
| Login | The owner presses "connect"; the dashboard shows the Smart-ID QR, redrawing it once a second, or the Mobile-ID control code. The service becomes "connected" when the login is fully verified, not when the phone confirms. |
| Agent tokens | Issue with grants per service and actor, revoke. |
| Audit log | Who called which tool, as whom, with what outcome. |

The dashboard starts nothing on its own: a login begins only on a click, and there is no background QR kept warm.

Its security does not rest on the port number. The owner opens it in a browser at localhost when working on the same machine, or at the machine's internal Tailscale address from elsewhere; there is no TLS and no certificate. It has its own listener with an explicit bind address (localhost by default, otherwise the Tailscale address), a password stored as a hash, throttled login attempts, short-lived admin sessions, CSRF protection, `Host` and `Origin` validation, and no caching of QR or credential responses. An agent token never opens it.

The first admin password is set in the browser: until one exists, every page of the dashboard leads to a setup page that asks for it, and that page closes for good once a password is stored. So whoever reaches the dashboard first sets the password; with the default bind address that is somebody on the machine itself. The password is changed later on the Password page, which asks for the current one. A lost password is reset on the machine with `tara-brokerd admin set-password`, while the daemon is stopped.

Connecting a service with Smart-ID:

```mermaid
sequenceDiagram
    actor O as Owner
    participant D as dashboard
    participant C as core
    participant T as TARA
    participant P as Portal
    O->>D: press connect
    D->>C: begin login (cancels any earlier attempt)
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
    C->>P: follow validated redirects, collect cookies
    C->>P: authenticated request, identify the principal
    C->>C: check the principal, store the session, schedule refresh
    D-->>O: connected
```

## Running it

The daemon runs on Linux as a systemd service: the headless binary `tara-brokerd`, started by a unit and back by itself after a reboot, controlled through the dashboard, with the state directory in the owner's home. Sessions live indefinitely while the machine runs. A Docker image is secondary packaging of the same binary and is not designed separately.

**`daemon.Run` has a lifecycle contract**, because every launcher depends on it:

- Start-up order: take the database (single-instance check), migrate, open the listeners, then recover sessions in the background. A failure before the listeners are open is returned as a start-up error, distinct from a normal shutdown; a session that cannot be recovered is not a start-up error.
- Readiness: `Run` reports when the listeners are open and what the dashboard and MCP addresses are.
- Shutdown order when the context ends: stop admitting calls, cancel queued operations, let the running operation of each service finish within a bound (a switch in flight is always allowed to finish), close the database last. Nothing may publish state after the database is released.

**Windows is deferred.** The requirement stands — the daemon must also run on Windows as an application the owner starts by hand and that lives in the tray — but the application is not designed in this document and is not part of the current work. What is fixed now, so that it stays possible later:

- The application will be a separate Go module with its own dependencies, build and release, coupled to the daemon only through `daemon.Run`. It is never built or shipped with the Linux daemon.
- The daemon module itself must not depend on one operating system: no `flock`, no unix sockets, no reliance on `0600` permissions. The one platform-specific piece — creating the state directory with owner-only access — is an adapter in the daemon module behind build tags. The Windows adapter is written when the application is.
- Open for that later design: the tray menu and whether it shows status, what quitting does to stored sessions, packaging and updates.

## Decisions

All decisions were taken by the project owner on 13 December 2026; the right-hand column is the price paid for each.

| Topic | Decision | Price |
| --- | --- | --- |
| Service boundary | One binary, services are Go packages | A new portal needs a rebuild |
| Identities | One person; other identities through representation | A second adult needs their own daemon under their own OS user |
| Sessions | One per service, operations queued | No parallel requests to one portal |
| Switching identity | Made sure of for every call, never restored; how depends on one measurement | Either nothing extra (the portal checks the personal code) or two extra requests per call |
| Choosing identity | Per call with `as`; omitted means the principal | The agent repeats the parameter for anyone else |
| MCP | One endpoint, three meta-tools | The agent does not see service tools in the list and asks for the description first |
| Network | Localhost or the owner's Tailscale network; no public address, no TLS in the daemon | ChatGPT cannot connect; transport security is Tailscale's |
| Agent access | A token per agent with grants per service and actor | Tokens have to be issued and revoked |
| Trust boundary | Tokens govern access through the router only | A process under the owner's OS account can read the database directly |
| Dashboard | Separate listener, admin password | One more secret |
| First admin password | Set by a local command of the daemon binary, never over the network | Needs shell access to the machine once |
| Login | From the dashboard only, on the owner's click | An agent cannot restore a session itself |
| Dead session | Status in the dashboard, an error to the agent; the daemon does nothing on its own | The owner learns of a dead session only by opening the dashboard or from an agent |
| Read only | The core's HTTP client allows declared endpoints only; no redirects on data requests; agents address reads only | Actions on the portals (booking a doctor, filing a return) are impossible; every endpoint has to be declared |
| Refresh | Indefinite while the service is enabled | A forgotten session lives until it is switched off by hand |
| Storage | One unencrypted SQLite database; token hashes, not tokens | Access to the file or a backup equals access to the sessions |
| Audit | A log of calls, denials and admin changes without response bodies | The log cannot show what exactly an agent read |
| Third parties in records | A grant for an actor covers everything the portal returns about that actor | A token for a child can learn the names of the child's relatives from the records |
| Platforms | Linux under systemd now; Windows deferred | The daemon module stays free of single-OS features so that Windows remains possible |
| Windows application | Deferred. Later: a separate Go module coupled to the daemon only through `daemon.Run` | No Windows build until then |
| Fate of the MVP | The code is not carried over; the daemon is written from scratch in this repository, replacing the MVP in place | The health tools are written a second time |

## What the daemon does not have compared with the MVP

| In the MVP | In the daemon |
| --- | --- |
| MCP tools `login` and `login_wait` | Login in the dashboard only |
| Tools `act`, `health_switch` and the file with the remembered identity | The `as` parameter per call |
| `health_refresh`, which an agent calls before a batch of requests | The daemon refreshes; the agent does not know about it |
| 23 tools in the shared MCP list | Three meta-tools |
| A `tara-broker mcp` process per agent and the `tara-keepalive` unit | One daemon reached over HTTP; no stdio command for now |
| A raw `http_get` of any URL for everyone | Path patterns the service declared, and only with the raw-read grant |
| `session-*.json`, `pending-*.json`, `actors/*.json` files | One SQLite database; unfinished logins in memory only |
| Raw portal JSON cut at 20 KB | Projected, typed results; lists paged with an explicit "incomplete" marker |

## Review outcome

The design was reviewed three times on 13 December 2026 by two independent agents that read this document, the MVP code and `LOG.md`. All findings were accepted except that agent isolation from the owner's OS account stays out of scope (recorded above as the trust boundary). What changed after the first round:

| Finding | Change |
| --- | --- |
| A cached active identity is wrong after a switch that timed out | The subject is "unknown" from the moment a switch is sent until it is verified against the portal |
| A raw GET can call `/sso/refresh`, `/sso/login` or another company's URL | Declared operations by path and class; identity parameters generated by the service; raw reads off by default |
| After a restart the daemon could take a child for "self" | The principal is stored separately from the active subject and verified on recovery |
| A lock per HTTP request lets the subject change inside one tool | The operation is the unit of exclusivity |
| A short call timeout does not guarantee a timely refresh | Per-service workers, refresh scheduled by verified expiry with priority, bounded queue |
| Success or disconnected is too coarse | Classified outcomes; only confirmed expiry disconnects |
| Revocation and disable did not reach queued calls | Session generation and a second authorization check when the operation starts |
| Listing actors disclosed the whole family to a narrow token | Discovery filtered by grant; three-valued "can be acted as" |
| A separate port is not a security boundary for the dashboard | Explicit bind address, TLS off loopback, CSRF, `Host`/`Origin` checks, throttling |
| Login was "done" when the phone confirmed | Single-flight login published only after full verification |
| Files, rename-based atomic writes and a lock file are fragile, especially on Windows | SQLite for all persistent state; an OS-held database lock as the single-instance guard |
| Tokens in clear text; error text in the audit log | Token hashes; structured outcome codes |
| Truncated JSON looks complete | Bounded results with an explicit marker |
| The MVP and the daemon could overlap during cutover | Ordered cutover: stop the MVP first |

The second round checked the revision. What it changed:

| Finding | Change |
| --- | --- |
| A switch that timed out can still be applied after a successful verification | A third subject state, "unsettled", with quarantine and, failing that, discarding the session |
| The generation was checked when work started but not when it finished | Compare-and-swap on the generation for every late completion; a unique ID per login attempt |
| "An exclusive lock on the database" was not a protocol | One pinned connection, lock taken and checked before anything else starts, no pool |
| A data read could be redirected to a login or maintenance endpoint | Redirects authorized against the initiating operation; requests built from typed parts |
| Recovery had no way out when it could not finish | Bounded retries, cancellation, discard with a reason; disable from every state |
| Refresh priority cannot interrupt a running operation | A hard deadline per operation derived from the verified expiry; a separate maintenance slot |
| One database connection could stall both services | Short transactions that never span portal I/O; paged audit queries |
| The audit row was written after the portal had answered | Admission row before, finalized before the result is returned |
| The actor rules disagreed between the two documents | One three-valued rule with defined transitions; an explicit policy for third parties in records |
| A cookie rotated by an ordinary read might never be saved | Credential changes persisted where they happen, under the generation check |
| `daemon.Run` had no lifecycle | Start-up, readiness and shutdown order defined |
| SQLite's journal and temporary files were unprotected | The whole state directory is owner-only; temporary storage in memory |
| No way to set the first admin password; no `Origin` check on MCP | A local command; `Origin` validated on the MCP listener |
| The stdio proxy was in no release | A mode of the daemon binary |
| Windows adapters were assigned to two places at once | Adapters in the daemon module behind build tags; the application itself deferred |

The third round, by a different model, looked for mechanisms that would not work as written and for ones that cost more than the failure they prevent. Where it conflicts with the earlier rounds, the third round's version stands.

| Finding | Change |
| --- | --- |
| Recovery ran before the listeners and discarded live sessions when the network was not up yet | Listeners first, recovery in the background, transport errors never discard |
| A caller's timeout or shutdown could cut a switch in half and create the ambiguity the design fears | Switches run on their own timeout, detached from caller, deadline and shutdown |
| One SQL statement cannot make the in-memory swap conditional | A per-service mutex across compare, write and publish; a fresh jar per session object; the generation is in memory only |
| The login chain cannot be built from declared parts, and passes through GovSSO | A separate rule for login: hop-by-hop host allow-list, hop limit |
| The quarantine rested on an interval that cannot be measured | Decided by one measurement: self-verifying reads if the portal checks the personal code, otherwise verify at the start of every call |
| A sticky "no" could be learned while the session was on the wrong person | A refusal counts only when the switch started from the principal |
| Four operation classes with no overlap rejected `current-user` | Two properties per endpoint; overlap allowed |
| Confirming the principal on recovery was undefined and proved little | Dropped; the principal is stored with the cookies in one transaction |
| "Confirmed expiry" had no definition | Only the service's liveness check confirms it |
| A single large document was permanently "incomplete" | Projected results; the limit applies after projection |
| Unauthenticated requests could grow the audit log | Counted in memory only |
| TLS needed a certificate source nobody named | Owner's decision: localhost or Tailscale, no TLS |
| Wake adapter, redirect authorization for reads, refusal on a changed principal, three storage-failure policies, a special path for cookie rotation, the stdio proxy, token-bound transport sessions | Removed or replaced by the simpler mechanism described in the text |

## Risks and what is not verified

The main risk: the service contract is designed from a single working portal.

| Risk | Consequence | What we do about it |
| --- | --- | --- |
| A contract from one example | e-MTA will not fit: its login and its way of selecting an identity are different | Identity handling, login steps and request construction are service methods, not core knowledge; the contract is revisited when e-MTA is connected |
| A dead session without notifications | An agent's background task fails and the owner finds out later | Accepted knowingly; the error tells the agent plainly "service not connected, log in through the dashboard" |
| Agents work worse with tools that are not in the list | Extra calls, argument mistakes | Full schemas in the service description, strict argument checking, stable error codes |
| A perpetual session in an unencrypted database | A copy of the database gives access to medical data | Accepted knowingly; the recommendation is to exclude it from backups |
| Declaring every endpoint is laborious | A new portal feature is unreachable until its path is declared | Accepted: it is the price of an enforceable read-only rule |

Facts about the portals that are not measured and that the design depends on, most important first:

1. Whether data endpoints refuse a request whose `x-upp-personal-code` differs from the active subject (`representatives` is known to ignore the header). This decides how the identity is made sure of.
2. Whether a login in the owner's own browser ends the daemon's session, that is, whether the portal allows two sessions for one person. If it does not, the daemon drops to "not connected" every time the owner uses the portal.
3. Whether a fresh session always starts on the principal, and whether `current-user` marks the principal apart from the active subject (a `SELF` relation, for example). The principal is read right after login on that assumption.
4. Whether Terviseportaal resets the active subject by itself, for example on refresh or after inactivity.
5. Whether the session can go directly from one child to another or must pass through the principal.
6. Whether a switch can still be applied after its request timed out.
7. Whether there is an absolute session lifetime despite successful refreshes; the measurements cover a short period only.
8. Whether the portal has a logout endpoint, so that disabling a service can end the session on the portal too.
9. Whether one Smart-ID confirmation can establish sessions on several portals.
10. How e-MTA's login, company selection and session expiry work today.

ChatGPT's requirements for MCP servers are written from memory and were not checked against OpenAI's documentation; this does not affect the "no public address" decision.

## Order of work

First the whole daemon on one portal (Terviseportaal), then e-MTA as the first service written against the finished contract.

1. Measurements on a live session from the list above; the first six shape the identity handling and come first.
2. `store`: the SQLite schema, migrations, the pinned connection with the exclusive lock, the protected state directory.
3. The core together with the service contract and the `health` service — the core's interfaces are the contract, so they are written against a real service: the TARA flow with single-flight login and the hop-by-hop redirect rule, session objects under a per-service mutex, the operation scheduler with deadlines, identity handling as the first measurement dictates, background recovery, the HTTP client that enforces declared endpoints. The core is tested against a fake portal that keeps a server-side subject and can delay or lose a switch.
4. The router: MCP over HTTP, three meta-tools, tokens and grants, two-step audit, projected results.
5. The dashboard: status, login by QR and Mobile-ID, enabling services, tokens, the log, its security measures, the local command for the admin password.
6. Cutover on Linux, in this order: stop `tara-keepalive.service` and every `tara-broker mcp` process and make sure they cannot restart; wait until none is running; start the daemon; log in afresh rather than importing the MVP's session file.
7. The `emta` service: reconnaissance of the login and of selecting the company, then the package against the contract; this is also where the contract is checked against a second portal.

Deferred, outside this order: the Windows application and a stdio proxy.

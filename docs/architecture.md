# tara-broker architecture: a singleton daemon

As of 13 December 2026. Revised the same day after three rounds of external design review; the changes they caused are listed in [Review outcome](#review-outcome).

## Summary

tara-brokerd owns portal sessions for one OS user. It exposes typed, permission-checked reads and selected writes over MCP. Each portal follows its own maintenance and expiry policy.

In the MVP the sessions live in files, and several independent processes read and refresh them. The portal keeps part of the session state on its side (the active person, the token expiry), so parallel processes break the session for each other. A singleton daemon removes the problem: one copy of the cookies in memory, one scheduler per service, and one SQLite database for everything that has to survive a restart.

The MVP below is historical. The 16 December 2026 target builds on health, fines, eesti and the merged control socket and login CLI. Follow the queue in docs/plan/README.md for staged implementation.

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

The daemon compiles reviewed Go packages. A generated catalog calls each portal’s Plugin constructor. Daemon assembly compiles one immutable policy per service and supplies the same ordered providers to core, dashboard and router. Only catalog imports concrete portal packages. New entries start disabled.

```mermaid
flowchart LR
    catalog --> portals["services/**"]
    portals --> providers["providers/govsso, direct, dokobit"]
    providers --> authn
    dashboard --> broker["tara.Broker"]
    control --> broker
    router --> broker
    router --> liveqr
    dashboard --> liveqr
    liveqr --> broker
    broker --> store
    broker --> runtime["scoped authentication and data clients"]
    runtime --> upstream["approved issuer and portal origins"]
```

A portal owns identity, cookies to retain, maintenance evidence, declared requests and tools. Each binding selects a reusable authentication provider and supplies preparation and finalization. A shared attempt runtime owns the temporary jar, transport, limits and clock. The optional Linux helper signs a single issuer-bound authentication proof. The provider owns its challenge protocol. The isolated browser wrapper, when approved, runs outside the daemon and dashboard. See contracts §§1 and 6 for dependencies and signatures. Compiled Go has host privileges. Require source review and isolated CI.

## The core

The core (`tara`) is the only owner of sessions: neither services, nor the router, nor the dashboard hold cookies or reach a portal around it.

**Sessions.** One person, one session per service. A live session is one object in memory with its own cookie jar and HTTP client; a new login or a recovery creates a new object with a fresh jar, never reuses the old one. Each service has one mutex and an in-memory **generation** counter that moves whenever the session is replaced, disabled or discarded. Anything that finishes later than it started — a refresh, a recovery, a login — publishes by compare-and-swap under that mutex: take the mutex, compare the generation with the one the work started under, and only if it matches write to the database and swap the in-memory session, all before releasing. Disable takes the same mutex. A stale completion fails the comparison and is dropped; whatever cookies it received landed in a jar that nobody uses any more. The generation is not stored: there is one process and one database connection, so the mutex is the whole guarantee. Two things are tracked separately and never confused:

- the **principal** is the person proved by the portal after authentication and persisted atomically with the session,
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

**Storage and scheduling.** Preserve the service worker, bounded queue, deadline reserve, generation guard and durable unsettled state. Publish a new session only after authenticated portal identity, effective expiry and atomic SQLite save. The private card PIN and safety marker are separate. See [Storage](#storage).

**Maintenance.** Renew invokes an explicit verified extension, Probe performs only approved liveness checks, Passive schedules no maintenance. Never advance expiry on transport failure. Apply the earliest verified or conservatively estimated time and binding or portal hard cap. GovSSO web bindings stop at 12 hours from authentication. SMIT fines has a separate estimate. Recovery checks the saved binding, cookie policy, original time anchor, liveness and principal. A 401/403 prompts confirmation. Neither a transient failure nor an exhausted estimate proves logout.

**Login.** One attempt per service follows Prepare → provider.Run → Finalize → CompleteLogin → guarded publication. A dashboard or owner socket may enroll. A MayLogin agent with a matching existing grant may start or join only a compatible agent attempt. Pin the owner at admission and again in the storage transaction. No stale completion can replace a newer session. Discard issuer cookies. Each client renders a link, image, comparison code, approved browser interaction or local card status. TARA has no classic Smart-ID.

**Disconnected services.** An agent may start a supported push using dashboard-saved inputs. Only the owner approves on the phone. Three agent calls per service per ten minutes across tokens, joins included. Automatic card reconnect requires an opted-in, enrolled owner, confirmed expiry or proven cap, a ready helper and no suspension. Disable clears eligibility. Manual cancellation survives restart.

**HTTP authority.** One declared origin and scoped client per portal. Separate issuer routes, authentication, service operations and named tool effects. Use exact request validators on multiplexed paths and never follow a data redirect. E10 and E13 gate writes by service, principal, actor and selected tool. E11’s labelled fine acknowledgment is the only read-grant exception. Never replay a message mutation on ambiguity. Preserve a sent receipt even when follow-up completion fails.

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
    NotConnected --> LoggingIn: owner, authorized agent or eligible card
    LoggingIn --> Connected: login fully verified and stored
    LoggingIn --> NotConnected: timeout, error or cancel
    LoggingIn --> Disabled: disabled in the dashboard
    Connected --> Connected: refresh verified
    Connected --> Recovering: daemon restart or time jump
    Connected --> NotConnected: expiry confirmed
    Connected --> Disabled: disabled in the dashboard
    NotConnected --> Disabled: disabled in the dashboard
```

Disable invalidates the generation, active attempts, viewer access, queued operations, session and card eligibility. Retain the principal, actor cache and dormant grants. A later owner change leaves old grants unmatched.

## Storage

One private SQLite database stores service and owner data. E17 keeps `card.lock` separately in the private state directory. The database holds two kinds of secrets encrypted: the ID card PIN1 in `card_pin` and the stored portal session secrets `sessions.cookies` and `sessions.landing_value`. Every encrypted value is sealed with AES-256-GCM under one random 32-byte data key, carries the `tbenc:v1:` prefix, and uses associated data naming its purpose, column and service row so a value cannot be swapped into another portal or column. Portal data, principals, grants, audit and settings stay unencrypted; only those secrets are encrypted.

The data key is wrapped with AES-256-GCM under a key derived from the owner's dashboard password with PBKDF2-SHA256 and its own salt, iteration count and key identifier. It is never written in plain form and exists only in memory while the broker is unlocked, so every start, update and reboot begins locked. Removing the wrapped key (with or without the initialization marker) does not silently create a new key: the encrypted columns are registered, the broker stays locked with the key missing and recovery needed, and every encrypted row stays byte for byte unchanged until the owner explicitly creates a new key and a later successful login replaces each row.

While locked, no stored session is used, checked, kept alive or deleted, no new login starts, and no card login is tried. The dashboard, `GET /v1/services` and MCP answers that need a secret say "the broker is locked, the owner must enter the password"; grants, audit and settings keep working. `store.Open` and a daemon start do not fail because of the lock. On unlock, stored sessions are restored and checked once per locked-to-unlocked transition, after the one-time takeover described below. A session that expired while the broker was locked is then reported as expired in the usual way. A value that cannot be decrypted (another key after an explicit new key, a damaged prefix or plaintext) is its own nonfatal result: its row and card state are kept, it is never deleted or suspended as corrupt or expired, it shows that a login is needed, and it counts as no usable session; a successful new login replaces it and a failed one removes nothing.

**One-time session takeover.** After updating from a version that stored session secrets as plaintext, the first unlock encrypts every legacy `sessions.cookies` and `sessions.landing_value` value, reads it back and replaces it in one transaction, and records `meta.session_encryption = 'done'` in that same transaction. It happens before any session is used or saved. A crash leaves either the old state or the new one. Set once, the marker stops later unlocks from treating missing prefixes or plaintext put there as legacy input. The database uses `secure_delete`, rollback-journal mode and `journal_size_limit = 0`; under exclusive locking the retained journal is truncated on commit, so after the takeover no plaintext copy remains in the database file, its journal or free pages.

**Copies, backups and an older broker.** A copy of the database or a backup contains the encrypted PIN and session secrets; it can be attacked offline by guessing the dashboard password, so the password must be strong. Root or a process that can read the running, unlocked daemon's memory can read the open data key and the decrypted secrets; the lock does not protect against that. Protect backups as credentials. An older broker refuses a newer schema before serving; it writes its lock row `meta.lock` before it finds the schema version, which is harmless, and all user data stays unchanged.

| Data | What is stored | Notes |
| --- | --- | --- |
| Services | Enabled flag | |
| Sessions | Cookies with their full attributes (host-only scope, path, Secure, expiry), the session's user agent, service-specific credentials | Only what the portal needs after login; TARA's cookies are not kept; cookies and the landing secret are encrypted at rest |
| Session lifecycle | Effective expiry, binding, auth anchor, maintenance and unsettled timestamps | Atomic with cookie rotation |
| Principals | The authenticated person per service | Separate from the active subject, which is never trusted from disk |
| Actors | The identities a service reported, with the "can be acted as" state and when it was last confirmed | A cache; rebuilt from the portal |
| Grants | Service, principal and actor, optional tool limits, write permission | Recheck at execution |
| Agent tokens | Hash, label, creation, revocation and MayLogin | No bearer value retained |
| Owner contact | Personal code and optional Mobile-ID phone, editable and clearable | Masked, absent from logs, audit, MCP, control socket and URLs |
| Card reconnect | Owner, eligibility, suspension and stop code | No PIN in plain form; PIN1 is one encrypted `card_pin` row |
| Admin credential | A password hash | |
| Audit log | One row per call, per denial of an authenticated agent and per administrative change | No response bodies; bounded by age and by size |

Every change is a transaction, which gives atomic writes on Linux and Windows alike — the temporary-file-and-rename approach is not atomic on Windows. The schema is versioned and migrated on start.

Rules the rest of the design relies on:

- **The whole state directory is protected, not just the database file.** SQLite keeps a journal next to the database. The daemon creates the directory with owner-only access, refuses to start if an existing directory is more open than that, and keeps temporary storage in memory. Rollback-journal mode is used; with a single connection WAL brings nothing. `secure_delete` is on and `journal_size_limit` is zero, so deleted session secrets and the replaced plaintext columns do not linger in free pages or in the retained rollback journal.
- **Transactions are short and never span portal I/O.** There is one connection, so a transaction that waited for a portal answer would stall every service. Dashboard queries over the audit log are paged, and retention cleanup runs in small batches.
- **Persist one session snapshot** under the service mutex on cookie or timing changes. Keep the original creation and authentication times.
- **Audit is written in two steps.** An admission row is committed before the portal is touched and finalized with the outcome before the result is returned. A row left unfinished by a crash is marked "interrupted" on the next start. An administrative change and its audit row are committed in one transaction.
- **One policy for storage failure.** The database is one local file, so its failures come together. If any write fails, the daemon enters "storage failed": it admits no agent calls and returns no results, keeps the live sessions refreshed in memory, shows the state in the dashboard and retries. It leaves the state when a write succeeds.
- **A revocation or a disable is committed before it is acknowledged.**

## Service contract and acting for someone else

A service is a Go package that describes one portal and registers with the daemon at build time. The core knows nothing about specific portals.

| What a service provides | Why |
| --- | --- |
| Name, title | Registration, the dashboard |
| Declared endpoints: origin, method, path pattern, parameters, agent-addressable or not, state-changing or not; the hosts of its own login steps | The boundary the HTTP client enforces |
| Login bindings | Prepare, reusable authentication provider, finalize, exact routes and cookie scope |
| Login completion: verify authentication; return the principal, the credentials to keep and the expiry | The session is published only after this |
| Session policy | Renew, Probe or Passive plus measured limits |
| Liveness check, which is also what confirms expiry | Recovery, status, telling an expired session from a refused resource |
| Outcome classification of portal answers | Telling an expired session from a refused actor or a malformed request |
| Request construction: headers that depend on the subject, exact media types, where credentials go | Terviseportaal needs `x-upp-personal-code` and vendor media types; these are service knowledge |
| Tools: name, description, argument schema, output schema, handler. A tool returns a projected, typed result, not the portal's raw JSON | The router gathers them into the shared MCP endpoint |
| Identities: list them, establish one and verify it, say what the answer to a switch means, report whether each can be acted as | Working for a child or a company; an optional part |
| Tool effects | Read or explicitly scoped write with validated body, no raw access |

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

Agents share one stateless endpoint. The base tools below remain available with a valid token. Services expose their own tools through describe and call.

| Meta-tool | What it does |
| --- | --- |
| list services | The services the token may use, their status and the identities the token may act as |
| describe service | The service's tools with descriptions, full argument schemas and output schemas |
| call | Service, tool, arguments and the optional identity `as` |

Add login and login_status together only to authorized tokens. Recheck permissions on each invocation. Only method and binding selectors accompany the service. No personal inputs. Return a short-lived single-use viewer URL, bounded QR snapshot when possible, or the comparison code. A viewer has no admin powers.

**Transport.** MCP over HTTP (Streamable HTTP). The listener binds to localhost by default. An owner whose agents run on other machines may bind it to the machine's Tailscale address instead; that is the owner's choice and the owner's setup, and the daemon offers nothing beyond the bind address for it. Tailscale already encrypts and authenticates the network, so the daemon terminates no TLS and needs no certificates; it has no public address. The meta-tools are plain request and response, so the endpoint is stateless: there are no transport sessions to bind or expire, and every request is authenticated by its token. The `Origin` header is validated independently of the token, as the Streamable HTTP specification requires. Claude Code and Codex both speak Streamable HTTP, so a stdio proxy is not built now.

**Clients.** Agents that run inside the private network are supported: Claude Code, Codex and other local MCP clients. ChatGPT is not supported: its connectors call the MCP server from OpenAI's cloud, which would need a public address.

**Tokens and grants.** Store the token hash. Grants bind the principal and actor and may restrict tools and writes. Reauthorize queued work when it runs. The separate MayLogin flag never confers read or write access. Revocation before session publication prevents an agent start from committing.

**Results.** Tools return projected, typed output — the fields an agent needs, not the portal's raw JSON — and the size limit applies to that. A 90 KB health certificate is therefore returned as its meaningful fields, not as a cut-off document. Where a result is a list that still exceeds the limit, it is returned bounded with an explicit "incomplete" marker and a way to ask for the next part. Errors are stable, machine-readable codes: not connected, denied, actor refused, queue full, timeout, upstream failure, storage failed.

**Audit.** Every call, every denial of an authenticated agent and every administrative change writes a row: time, agent, service, tool, requested identity, verified identity, outcome code. Requests without a valid token are only counted in memory, so another host on the tailnet cannot grow the database. The row is admitted before the portal is touched and finalized before the result is returned (see [Storage](#storage)). Outcomes are structured codes, never the portal's error text. Response bodies are not stored, and the log is bounded by age and by size. Exclude message text, subjects, contact details, tickets and authentication artifacts. Distinguish partial and unknown delivery.

**Trust boundary.** Tokens and grants govern agents that reach the data through the router. They are not a defence against a process that runs under the owner's OS account and can read the database file directly; such a process is trusted by definition. Isolating agents from the daemon's files is outside this design.

## Dashboard

The password-protected dashboard manages portal and token settings. The owner socket handles login and status. Ticket holders see a single scoped attempt.

| Function | Behaviour |
| --- | --- |
| Service list | Enabled services first and a searchable catalog by category |
| Status | Verified or estimated deadline, pending login, last maintenance and warnings |
| Login | Select a supported binding and method. Save, edit or clear masked owner push details separately. |
| Agent tokens | Issue, edit and revoke principal/actor grants, tool and write limits and optional MayLogin. |
| Audit log | Who called which tool, as whom, with what outcome. |

A dashboard page load never starts a login. Explicit agent requests and eligible automatic card recovery use the same runner.

Its security does not rest on the port number. The owner opens it in a browser at localhost when working on the same machine, or at the machine's internal Tailscale address from elsewhere; there is no TLS and no certificate. It has its own listener with an explicit bind address (localhost by default, otherwise the Tailscale address), a password stored as a hash, throttled login attempts, short-lived admin sessions, CSRF protection, `Host` and `Origin` validation, and no caching of QR or credential responses. An agent token never opens it.

The first admin password is set in the browser: until one exists, every page of the dashboard leads to a setup page that asks for it, and that page closes for good once a password is stored. So whoever reaches the dashboard first sets the password; with the default bind address that is somebody on the machine itself. The password is changed later on the Password page, which asks for the current one. A lost password is reset on the machine with `tara-brokerd admin set-password`, while the daemon is stopped.

**Live pages.** Exact ticket redemption and viewer routes run under the normal security headers, Host, Origin and setup checks. Admin routes retain session authentication and CSRF. Exchange each ticket once for a scoped browser credential. End it with its attempt. A comparison code may be displayed to the permitted agent and viewer. Neither receives the stored inputs.

Load provider JS only on an isolated approved integration site. The viewer permits that exact frame, checks source, origin, phase and challenge, and submits a single protected result. A manual browser chooser requires owner authorization. Only verified session-bound offers support stored agent pushes. The observed Dokobit widget alone does not prove that support. See contracts §11.

## Running it

The daemon runs on Linux as a systemd service: the headless binary `tara-brokerd`, started by a unit and back by itself after a reboot, controlled through the dashboard, with the state directory in the owner's home. Session duration follows the selected binding and portal policy. A Docker image is secondary packaging of the same binary and is not designed separately.

**`daemon.Run` has a lifecycle contract**, because every launcher depends on it:

- Start-up order: take the database (single-instance check), migrate, open the listeners, then recover sessions in the background. A failure before the listeners are open is returned as a start-up error, distinct from a normal shutdown; a session that cannot be recovered is not a start-up error.
- Readiness: `Run` reports when the listeners are open and what the dashboard and MCP addresses are.
- Shutdown order when the context ends: stop admitting calls, cancel queued operations, let the running operation of each service finish within a bound (a switch in flight is always allowed to finish), close the database last. Nothing may publish state after the database is released.

**Windows is deferred.** The requirement stands — the daemon must also run on Windows as an application the owner starts by hand and that lives in the tray — but the application is not designed in this document and is not part of the current work. What is fixed now, so that it stays possible later:

- The application will be a separate Go module with its own dependencies, build and release, coupled to the daemon only through `daemon.Run`. It is never built or shipped with the Linux daemon.
- Linux and macOS support a private 0600 Unix control socket. The optional helper is Linux-only with PC/SC. A Windows adapter is deferred.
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
| MCP | Three base tools and two permission-dependent login tools | Discovery is token-specific |
| Network | Localhost or the owner's Tailscale network; no public address, no TLS in the daemon | ChatGPT cannot connect; transport security is Tailscale's |
| Agent access | A token per agent with grants per service and actor | Tokens have to be issued and revoked |
| Trust boundary | Tokens govern access through the router only | A process under the owner's OS account can read the database directly |
| Dashboard | Separate listener, admin password | One more secret |
| First admin password | Owner setup page or local command | Protect first-run access |
| Login | Owner, authorized agent or eligible card | Manual first enrollment |
| Dead session | Explicit or eligible automatic reconnect | Recheck principal before saving |
| Effects | Named writes and the E11 exception | No raw access or automatic mutation replay |
| Refresh | Per-binding and per-portal bounds | Renewal cannot exceed the hard cap |
| Storage | Private SQLite plus separate card files | Protect backups as credentials |
| Audit | A log of calls, denials and admin changes without response bodies | The log cannot show what exactly an agent read |
| Third parties in records | A grant for an actor covers everything the portal returns about that actor | A token for a child can learn the names of the child's relatives from the records |
| Platforms | Linux under systemd now; Windows deferred | The daemon module stays free of single-OS features so that Windows remains possible |
| Windows application | Deferred. Later: a separate Go module coupled to the daemon only through `daemon.Run` | No Windows build until then |
| Fate of the MVP | The code is not carried over; the daemon is written from scratch in this repository, replacing the MVP in place | The health tools are written a second time |

## What the daemon does not have compared with the MVP

| In the MVP | In the daemon |
| --- | --- |
| MVP login and wait | Permission-gated login and login_status with one-time viewer |
| Tools `act`, `health_switch` and the file with the remembered identity | The `as` parameter per call |
| `health_refresh`, which an agent calls before a batch of requests | The daemon refreshes; the agent does not know about it |
| 23 tools in the shared MCP list | Three base meta-tools and an optional login pair |
| A `tara-broker mcp` process per agent and the `tara-keepalive` unit | One daemon reached over HTTP; no stdio command for now |
| Generic http_get | Typed declared tools only |
| `session-*.json`, `pending-*.json`, `actors/*.json` files | One SQLite database; unfinished logins in memory only |
| Raw portal JSON cut at 20 KB | Projected, typed results; lists paged with an explicit "incomplete" marker |

## Review outcome

The design was reviewed three times on 13 December 2026 by two independent agents that read this document, the MVP code and `LOG.md`. All findings were accepted except that agent isolation from the owner's OS account stays out of scope (recorded above as the trust boundary). What changed after the first round:

| Finding | Change |
| --- | --- |
| A cached active identity is wrong after a switch that timed out | The subject is "unknown" from the moment a switch is sent until it is verified against the portal |
| A raw GET can call `/sso/refresh`, `/sso/login` or another company's URL | Declared operations by path and class; identity parameters generated by the service; no raw reads |
| After a restart the daemon could take a child for "self" | The principal is stored separately from the active subject and verified on recovery |
| A lock per HTTP request lets the subject change inside one tool | The operation is the unit of exclusivity |
| A short call timeout does not guarantee a timely refresh | Per-service workers, refresh scheduled by verified expiry with priority, bounded queue |
| Success or disconnected is too coarse | Classified outcomes; only confirmed expiry disconnects |
| Revocation and disable did not reach queued calls | Session generation and a second authorization check when the operation starts |
| Listing actors disclosed the whole family to a narrow token | Discovery filtered by grant; three-valued "can be acted as" |
| A separate port is not a security boundary for the dashboard | Explicit bind address, TLS off loopback, CSRF, `Host`/`Origin` checks, throttling |
| Login was "done" when the phone confirmed | Single-flight login published only after full verification |
| Shared session files | SQLite sessions and single-instance locking, separate helper safety files |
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
| Stolen state directory | Access to sessions and stored owner details | Restrict access and exclude from uncontrolled backups |
| Declaring every endpoint is laborious | A new portal feature is unreachable until its path is declared | Review every operation and restrict each effect by tool |

Facts about the portals that are not measured and that the design depends on, most important first:

1. Whether data endpoints refuse a request whose `x-upp-personal-code` differs from the active subject (`representatives` is known to ignore the header). This decides how the identity is made sure of.
2. Whether a login in the owner's own browser ends the daemon's session, that is, whether the portal allows two sessions for one person. If it does not, the daemon drops to "not connected" every time the owner uses the portal.
3. Whether a fresh session always starts on the principal, and whether `current-user` marks the principal apart from the active subject (a `SELF` relation, for example). The principal is read right after login on that assumption.
4. Whether Terviseportaal resets the active subject by itself, for example on refresh or after inactivity.
5. Whether the session can go directly from one child to another or must pass through the principal.
6. Whether a switch can still be applied after its request timed out.
7. GovSSO web sessions have a 12 h cap. Confirm each independent portal lifetime and refresh permission separately.
8. Whether the portal has a logout endpoint, so that disabling a service can end the session on the portal too.
9. Whether one Smart-ID confirmation can establish sessions on several portals.
10. How e-MTA's login, company selection and session expiry work today.

ChatGPT's requirements for MCP servers are written from memory and were not checked against OpenAI's documentation; this does not affect the "no public address" decision.

## Order of work

Use the [plan queue](plan/README.md). The catalog and runner precede agent login, policy and the helper. Native and widget-backed patient portals follow. Both include separately authorized doctor messaging. All implementation tests are offline. The owner chooses and initiates the first real send.

# Diagrams

Pictures of the application as it is specified in `docs/architecture.md` and `docs/plan/contracts.md`. When a diagram and those documents disagree, the documents win.

## 1. The system and its surroundings

```mermaid
flowchart LR
    owner["Owner"]
    phone["Owner's phone<br/>Smart-ID or Mobile-ID"]
    agents["Agents<br/>Claude Code, Codex"]
    subgraph box["Owner's machine, one OS user"]
        daemon["tara-brokerd"]
        db[("broker.db<br/>SQLite")]
    end
    tara["TARA and GovSSO<br/>tara.ria.ee, govsso.ria.ee"]
    portal["Terviseportaal<br/>minu.terviseportaal.ee"]
    owner -- "browser, localhost or Tailscale<br/>admin password" --> daemon
    agents -- "MCP over HTTP, localhost or Tailscale<br/>bearer token" --> daemon
    daemon --- db
    daemon -- "login chain" --> tara
    daemon -- "declared GET requests,<br/>refresh, identity switch" --> portal
    tara -. "confirmation request" .-> phone
    owner -. "scans QR, enters PIN1" .-> phone
```

## 2. Packages and who imports whom

An arrow means "imports" in non-test code. Nothing imports `mvp`. The router and the dashboard use the core only through the interface `tara.Broker`. Dashed boxes are imported by tests only.

```mermaid
flowchart TB
    cmd["cmd/tara-brokerd"]
    daemon["daemon<br/>Run: start and stop order"]
    router["router<br/>MCP, tokens, grants, audit"]
    dashboard["dashboard<br/>owner's web pages"]
    health["services/health<br/>Terviseportaal plugin"]
    service["service<br/>Tool, Provider"]
    tara["tara<br/>core, Broker and Client interfaces"]
    store["store<br/>SQLite"]
    taratest["tara/taratest<br/>FakeBroker, FakeClient, CheckProvider"]
    fake["testutil/fakeportal<br/>fake portal, TARA, GovSSO, fake clock"]
    cmd --> daemon
    cmd --> dashboard
    cmd --> store
    daemon --> router
    daemon --> dashboard
    daemon --> health
    daemon --> service
    daemon --> tara
    daemon --> store
    router --> service
    router --> tara
    router --> store
    dashboard --> tara
    dashboard --> store
    health --> service
    health --> tara
    service --> tara
    tara --> store
    taratest --> tara
    taratest --> service
    classDef testonly stroke-dasharray: 5 5
    class taratest,fake testonly
```

## 3. Inside the core: one service

```mermaid
flowchart TB
    run["Core.Run<br/>called by the router"]
    subgraph st["state under svc.mu"]
        pending["pending operations<br/>at most 16, oldest first"]
        flags["flags and times:<br/>needRecover, needDiscover,<br/>refresh and recovery retry times"]
        sess["generation, session, status"]
    end
    subgraph worker["one worker goroutine per service"]
        next["next: decide what to do now"]
        recover["recover"]
        persist["persist: write what is<br/>in memory but not stored"]
        refresh["refresh"]
        discover["discover actors"]
        op["operation:<br/>budget, Authorize, identity, tool, Finish"]
        wait["wait for a wake-up<br/>or the next due time"]
    end
    login["login attempt<br/>own goroutine, own cookie jar"]
    storebox[("store")]
    portal["Portal"]
    run -- "append, or queue_full" --> pending
    run -. "wake (never blocks)" .-> wait
    next --> recover
    next --> persist
    persist --> sess
    next --> refresh
    next --> discover
    next --> op
    next --> wait
    wait --> next
    pending --> next
    flags --> next
    recover -- "one request at a time" --> portal
    refresh --> portal
    discover --> portal
    op --> portal
    recover -- "publish if generation matches" --> sess
    refresh -- "publish if generation matches" --> sess
    op -- "publish if generation matches" --> sess
    login -- "publish if still the current attempt" --> sess
    sess --- storebox
    login --> portal
```

## 4. States of a service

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

## 5. One call from an agent

```mermaid
sequenceDiagram
    participant A as Agent
    participant R as router
    participant C as core worker
    participant H as plugin tool
    participant S as store
    participant P as Portal
    A->>R: call(service, tool, args, as) + bearer token
    R->>S: find token by hash, load grants
    R->>R: service granted? actor granted?
    R->>C: Run(service, as, hooks, fn)
    Note over C: waits for earlier operations and refreshes
    C->>C: enough time before the refresh reserve?
    Note over R,C: if the operation ends before this point (not connected, queue full,<br/>caller gave up while queued), the core calls hooks.Reject once instead
    C->>R: hooks.Authorize(principal)
    R->>S: token still valid, actor still granted?
    R->>S: audit row "pending"
    C->>P: GET current-user
    P-->>C: current subject
    opt subject is not the wanted actor
        C->>P: PUT current-user (own timeout, never cut short)
        C->>P: GET current-user
        P-->>C: verified subject
    end
    C->>H: handler(op, args)
    H->>P: declared GET requests as the subject
    P-->>H: JSON
    H-->>C: projected result
    opt session is flagged unsettled
        C->>P: GET current-user
        P-->>C: must still be the subject, else the result is dropped
    end
    C->>S: save changed cookies
    C->>R: hooks.Finish(subject, result, error)
    R->>R: build the envelope, check the size
    R->>S: audit row finished with the outcome
    R-->>C: final result
    C-->>R: Run returns
    R-->>A: subject and data, or code and message
    Note over R,C: Finish runs even when the agent has stopped waiting
```

## 6. Making sure of the identity

What `ensureSubject` does before a tool runs. `P` is the principal. Every "GET current-user" that fails stops the operation; a 401 or 403 anywhere goes to the liveness check (diagram 8) instead of being read as a refusal.

```mermaid
flowchart TB
    start["wanted actor W<br/>(empty means P)"]
    known{"W is P, or W is in the<br/>actor cache and not 'no'?"}
    refuse["actor_refused<br/>no portal request"]
    cur["GET current-user"]
    curok{"answered?"}
    stop["upstream_failure,<br/>or liveness check on 401/403"]
    same{"current = W?"}
    ok["run the tool as W"]
    budget{"enough time left<br/>for a switch?"}
    late["timeout<br/>nothing sent"]
    sw["PUT current-user W<br/>detached, own timeout"]
    res{"answer"}
    verify["GET current-user"]
    match{"= W?"}
    rb["GET current-user<br/>(read back)"]
    unchanged{"subject unchanged?"}
    was404{"was it a 404?"}
    fromP{"was the session on P?"}
    viaP["switch to P, verify,<br/>then switch to W once more"]
    no["record 'no' for W<br/>actor_refused"]
    amb["flag session unsettled<br/>upstream_failure, no data"]
    proto["upstream_failure"]
    start --> known
    known -- no --> refuse
    known -- yes --> cur --> curok
    curok -- no --> stop
    curok -- yes --> same
    same -- yes --> ok
    same -- no --> budget
    budget -- no --> late
    budget -- yes --> sw --> res
    res -- "200" --> verify
    res -- "404, 400, 406, 415" --> rb
    res -- "401, 403" --> stop
    res -- "5xx, timeout, broken connection" --> amb
    verify --> match
    match -- yes --> ok
    match -- "no, or no answer" --> amb
    rb --> unchanged
    unchanged -- "no, or no answer" --> amb
    unchanged -- yes --> was404
    was404 -- no --> proto
    was404 -- yes --> fromP
    fromP -- yes --> no
    fromP -- no --> viaP
    viaP -- "200 and verified" --> ok
    viaP -- "404 from P, read back unchanged" --> no
    viaP -- "anything else" --> amb
```

## 7. Login with Smart-ID

```mermaid
sequenceDiagram
    actor O as Owner
    participant D as dashboard
    participant C as core (login attempt)
    participant T as TARA
    participant G as GovSSO
    participant P as Portal
    participant S as store
    O->>D: press "Connect", choose Smart-ID
    D->>C: BeginLogin (cancels an earlier attempt)
    C-->>D: attempt id, state "pending"
    C->>P: GET /sso/login
    P-->>C: 302 to GovSSO
    C->>G: GET, host checked against the allow-list first
    G-->>C: 302 to TARA
    C->>T: GET /auth/init
    T-->>C: login page with CSRF token
    C->>T: POST /auth/sid/qr-code/init
    loop every second, until COMPLETED or 5 minutes
        C->>T: GET /auth/sid/qr-code/poll
        T-->>C: status, re-signed device link
        D->>C: Login() status
        D-->>O: fresh QR code
        O-->>T: at some point: scan, confirm with PIN1
    end
    C->>T: POST /auth/accept
    T-->>C: 302 chain through GovSSO back to the portal
    C->>P: follow, collect the session cookie
    C->>C: drop TARA and GovSSO cookies
    C->>P: GET current-user, GET token-info
    P-->>C: principal, expiry
    C->>C: under the state mutex: still the current attempt, same generation?
    C->>S: save principal and session in one transaction
    C->>C: new generation, state "connected", wake the worker
    D-->>O: connected
```

## 8. Refresh and recovery

```mermaid
flowchart TB
    subgraph refresh["Refresh, in the worker"]
        due{"now >= expiry - 5 min,<br/>and no retry time pending?"}
        doref["GET /sso/refresh, then token-info"]
        rres{"result"}
        saved["new expiry in memory and in the store<br/>retry state cleared"]
        retry["retry after 5 s, doubling to 60 s<br/>session is kept"]
        live["liveness check"]
        dead["delete session<br/>not connected: expired"]
        due -- yes --> doref --> rres
        rres -- "verified expiry" --> saved
        rres -- "transport error, 5xx" --> retry
        rres -- "401 or 403" --> live
        live -- "token-info 401" --> dead
        live -- "alive: refresh still unconfirmed" --> retry
        live -- "no answer" --> retry
    end
    subgraph recovery["Recovery, on start or after a time jump"]
        load{"stored session?"}
        never["not connected"]
        past{"stored expiry in the past?"}
        rec["state: recovering<br/>listeners are already open"]
        lv{"liveness"}
        conn["connected<br/>then discover actors"]
        wait["retry with the same backoff"]
        gone{"stored expiry passed?"}
        load -- no --> never
        load -- "unreadable" --> dead2["delete, not connected: unreadable"]
        load -- yes --> past
        past -- yes --> dead3["delete, not connected: expired"]
        past -- no --> rec --> lv
        lv -- alive --> conn
        lv -- "401" --> dead3
        lv -- "transport error, 403, 5xx" --> gone
        gone -- yes --> dead3
        gone -- no --> wait --> lv
    end
```

## 9. Database

```mermaid
erDiagram
    services {
        TEXT name PK
        INTEGER enabled
    }
    principals {
        TEXT service PK
        TEXT id
        TEXT name
        INTEGER updated_at
    }
    sessions {
        TEXT service PK
        TEXT user_agent
        TEXT cookies "JSON array"
        INTEGER expires_at
        INTEGER refreshed_at
        INTEGER unsettled_since "NULL when not flagged"
        INTEGER created_at
    }
    actors {
        TEXT service PK
        TEXT principal_id PK
        TEXT id PK
        TEXT name
        TEXT kind
        TEXT relation
        TEXT switchable "yes, no, unknown"
        INTEGER checked_at
    }
    tokens {
        INTEGER id PK
        TEXT label UK
        BLOB hash UK "SHA-256 of the token"
        INTEGER created_at
        INTEGER revoked_at "NULL while valid"
    }
    grants {
        INTEGER token_id PK, FK
        TEXT service PK
        TEXT principal_id PK
        TEXT actor_id PK
    }
    admin {
        INTEGER id PK "always 1"
        TEXT password_hash
        INTEGER updated_at
    }
    audit {
        INTEGER id PK
        INTEGER at
        TEXT kind "call, denied, admin"
        TEXT agent
        TEXT service
        TEXT tool
        TEXT requested_actor
        TEXT verified_actor
        TEXT outcome
        INTEGER finished_at
    }
    meta {
        TEXT key PK
        TEXT value
    }
    tokens ||--o{ grants : "foreign key, cascade"
    services |o..o| sessions : "by name"
    services |o..o| principals : "by name"
    principals |o..o{ actors : "by service and principal id"
    actors |o..o{ grants : "by service, principal id, actor id"
```

Only `grants.token_id` is a real foreign key. The dotted lines are matches by value that the code relies on; the database does not enforce them, and either side can exist without the other (cached actors and grants outlive a change of principal). Audit rows refer to nothing: they keep the token's label as text.

## 10. Start and stop order

```mermaid
flowchart LR
    subgraph up["daemon.Run starts"]
        a1["open database<br/>take exclusive lock"] --> a2["mark unfinished<br/>audit rows interrupted"] --> a3["open both listeners"] --> a4["core.Start:<br/>recovery in background"] --> a5["serve MCP and dashboard<br/>call ready"]
    end
    subgraph down["context ends, or the database connection is lost"]
        b1["core.Close: admit nothing,<br/>fail queued, cancel logins"]
        b2["HTTP servers: Shutdown,<br/>waiting handlers finish"]
        b3["running operations finish<br/>(cancelled after the grace period)"]
        b4["stop housekeeping"]
        b5["close database last"]
        b1 --> b3
        b2 --> b3
        b3 --> b4 --> b5
    end
    a5 -.-> b1
    a5 -.-> b2
```

## 11. Stages of the work

```mermaid
flowchart LR
    e0["E0 Measurements<br/>and fixtures"]
    e1["E1 Layout"]
    e2["E2 Store"]
    e3a["E3-T1<br/>basic types"]
    em1["EM-T1 FakeBroker<br/>EM-T2 FakeClient"]
    e3b["E3-T2 to T20<br/>core + fake portal"]
    e4a["E4-T1<br/>service package"]
    em3["EM-T3<br/>conformance suite"]
    e4c["E4-T2, T3<br/>plugin skeleton, first tools"]
    e4b["E4-S1, T4 to T11<br/>projections, tools"]
    e4d["E4-T12<br/>integration test"]
    e5["E5 Router<br/>tested on FakeBroker"]
    e6["E6 Dashboard<br/>tested on FakeBroker"]
    e7a["E7-T1 to T5<br/>daemon, end-to-end test"]
    e7b["E7-T6 rehearsal<br/>E7-T7 cutover"]
    e7c["E7-T8<br/>remove the MVP"]
    e8["E8 e-MTA"]
    e1 --> e2 --> e3a --> em1 --> e3b
    em1 --> e4a --> em3 --> e4c --> e4b --> e4d
    e3b --> e4d
    e0 -- "T3: who a fresh session is" --> e4c
    em1 --> e5
    em1 --> e6
    e2 --> e5
    e2 --> e6
    e4a --> e5
    e0 --> e4b
    e3b --> e7a
    e4d --> e7a
    e5 --> e7a
    e6 --> e7a
    e0 --> e7b
    e7a --> e7b --> e7c --> e8
    e0 -. "may allow a simpler identity check" .-> e3b
```

## 12. What is tested against what

Two interfaces are the seams. On each, a fake from `tara/taratest` stands in for the real thing.

```mermaid
flowchart TB
    subgraph upper["above tara.Broker"]
        router["router"]
        dashboard["dashboard"]
    end
    broker{{"tara.Broker"}}
    core["tara.Core"]
    fakebroker["taratest.FakeBroker<br/>scripted states, logins, errors"]
    client{{"tara.Client"}}
    plugin["plugin: services/health<br/>later services/emta, ..."]
    realclient["core's client<br/>declared endpoints, one session"]
    fakeclient["taratest.FakeClient<br/>canned responses, same request rules"]
    conf["taratest.CheckProvider<br/>conformance suite for every plugin"]
    fakeportal["testutil/fakeportal<br/>portal + TARA + GovSSO in memory"]
    router --> broker
    dashboard --> broker
    broker -- "production, E7 end-to-end test" --> core
    broker -- "router and dashboard tests" --> fakebroker
    core --> realclient
    plugin --> client
    client -- "production" --> realclient
    client -- "plugin unit tests" --> fakeclient
    conf --> plugin
    conf --> fakeclient
    realclient -- "core tests, one integration test per plugin" --> fakeportal
```


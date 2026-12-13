# Service plugin contract

How a service plugin and the core talk to each other. A **plugin** is a Go package under `services/` that describes one portal and is compiled into the daemon; it is not loaded at runtime. The Go declarations are in `docs/plan/contracts.md` sections 4 to 7; this document says what they mean and what each side promises.

```mermaid
flowchart LR
    subgraph daemon["tara-brokerd"]
        router["router"]
        dash["dashboard"]
        broker{{"tara.Broker"}}
        core["*tara.Core"]
        client{{"tara.Client"}}
        plugin["plugin<br/>services/health"]
    end
    portal["Portal"]
    router -- "Run, Status, Actors" --> broker
    dash -- "Status, Enable, BeginLogin, ..." --> broker
    broker --> core
    core -- "calls: CompleteLogin, Refresh, Liveness,<br/>Current, Switch, ListActors, tool handlers" --> plugin
    plugin -- "Do(declared endpoint)" --> client
    client --> core
    core -- "HTTP with the session's cookies" --> portal
```

There are two boundaries, and each has an interface and a mock:

| Boundary | Interface | Real implementation | Mock |
| --- | --- | --- | --- |
| router and dashboard → core | `tara.Broker` | `tara.Core` | `taratest.FakeBroker` |
| plugin → core | `tara.Client` | the session's client inside `tara.Core` | `taratest.FakeClient` |

The plugin itself is the third interface (`tara.Service`, `tara.IdentityService`, `service.Provider`); the core calls it.

## What a plugin provides

| Piece | Interface | Required |
| --- | --- | --- |
| Name, title, origin, declared endpoints | `tara.Service` | yes |
| Where login starts and which extra hosts the chain may pass | `tara.Service` | yes |
| `CompleteLogin`, `Refresh`, `Liveness` | `tara.Service` | yes |
| `Current`, `Switch`, `ListActors` | `tara.IdentityService` | only if the portal lets one person act for others |
| Tools | `service.Provider` | yes, at least one |

## When the core calls the plugin

| Method | When | Client mode | Subject of the session at that moment |
| --- | --- | --- | --- |
| `Endpoints`, `Origin`, `Name`, `Title`, `LoginStart`, `LoginHosts`, `Tools` | at start, and whenever needed | — | — |
| `CompleteLogin` | once, after the login chain has come back to the service's origin | service | the person who just logged in |
| `Liveness` | during recovery; after a 401 or 403 from anything else | service | unknown |
| `Refresh` | before the session expires, and before an operation that would not fit | service | unknown |
| `Current` | at the start of every agent operation; after a switch; at the end of an operation while the session is flagged unsettled | service | this is what it finds out |
| `Switch` | when `Current` is not the wanted actor | service | not the wanted actor |
| `ListActors` | after login, after recovery, on "rediscover" | service | verified to be the principal |
| a tool's `Handler` | inside an agent operation | agent | verified to be `op.Subject` |

## What the core guarantees to a plugin

1. **One call at a time per session.** Everything done on a published session — tool handlers, `Liveness`, `Refresh`, `Current`, `Switch`, `ListActors` — runs one after another, and no two portal requests of one session overlap. The declaration methods (`Name`, `Title`, `Origin`, `Endpoints`, `Tools`, `LoginStart`, `LoginHosts`) can be called at any time from any goroutine and must return the same values every time. `CompleteLogin` runs on a new session that nothing else uses yet; it may overlap with work on the old session. A stateless plugin needs no locking.
2. **The client is the only way to the portal.** It carries the session's cookies, sets `User-Agent` and `Accept-Language` itself, adds the headers the plugin passes, follows no redirects and returns the status as it is. Its errors are the ones listed in contracts section 5.
3. **`op.Subject` is verified.** When a tool handler runs, the core has just read from the portal that the session resolves to `op.Subject`.
4. **A deadline.** The `ctx` of a tool handler and of actor discovery ends before the session's refresh reserve. `Liveness`, `Refresh` and `CompleteLogin` get a context limited to one request timeout. `Switch` gets a context that neither the caller nor a shutdown can cancel, with its own timeout. The client refuses requests once the operation is over, whatever `ctx` the plugin passes.
5. **Arguments are passed through untouched.** `args` is exactly what the agent sent; the core does not validate it.
6. **Persistence is the core's job.** Cookies, expiry and the actor cache are stored by the core. A plugin stores nothing.

## What a plugin guarantees to the core

1. **Stateless between calls.** No fields that change after construction: no cached personal code, no cached expiry, no "current actor". Everything a method needs comes from its arguments or from the portal.
2. **Only declared endpoints, only through the client.** No `net/http` client of its own, no other network access, no file access, no goroutines, no timers.
3. **Tools only read.** A tool handler requests only endpoints with `AgentReadable: true`. The client refuses anything else, so a violation shows up as `bad_request`. A handler does not keep `op.Client` after it returns: the client stops working then.
4. **The person comes from `op.Subject`.** No tool has an argument that names a person or a company. Parameters that select an identity are built from `op.Subject`.
5. **Strict arguments.** Every handler starts with `service.DecodeArgs`; an unknown argument is `bad_request` and no request is sent.
6. **The status mapping below, without exceptions.**
7. **Nothing from a response body in an error.** Error messages are fixed strings written in the plugin, plus at most a status code.
8. **Bounded, projected results.** A tool returns chosen fields, not the portal's JSON, and stays under `tara.ResultLimit` bytes when marshalled. Lists use the envelope of contracts section 7 (`items`, `total`, `offset`, `complete`, `next_offset`) and return whole items; a single document is never cut.
9. **`Liveness` is the authority on expiry.** It returns `tara.ErrExpired` only when the portal's own session check says the session is dead.
10. **`Current` is cheap and safe to repeat.** It is called several times per operation.

## Status mapping

What a plugin returns for a portal answer. `Client.Do` itself returns an error only for transport failures, redirects and undeclared requests; for any HTTP status it returns the response.

| Situation | In `Liveness` | In `Switch` | Everywhere else |
| --- | --- | --- | --- |
| 2xx | expiry | `SwitchApplied` | result |
| 401 | `tara.ErrExpired` | `SwitchAmbiguous` + `tara.ErrMaybeExpired` | `tara.ErrMaybeExpired` |
| 403 | `tara.ErrMaybeExpired` | `SwitchAmbiguous` + `tara.ErrMaybeExpired` | `tara.ErrMaybeExpired` |
| the portal's "not this identity" answer (health: 404) | — | `SwitchDenied` | — |
| 404 (not the identity refusal) | upstream | — | `resource_denied` |
| request rejected as malformed (400, 406, 415) | upstream | `SwitchProtocol` | upstream |
| 429 | upstream | `SwitchAmbiguous` + upstream | upstream |
| 5xx, or an error from `Client.Do` | upstream (the error from `Do` unchanged) | `SwitchAmbiguous` + that error | upstream (the error from `Do` unchanged) |

"upstream" means `tara.Errf(tara.CodeUpstream, ...)`. The core turns `ErrMaybeExpired` into either "not connected" (if `Liveness` confirms) or `resource_denied`.

## Testing a plugin

A plugin is tested at three levels. The first two need no core and no network at all.

1. **Unit tests with `taratest.FakeClient`.** The fake client holds canned answers per endpoint name and enforces the same request rules as the real one (`tara.CheckRequest`). A test builds an `Op` with `taratest.NewOp`, calls the handler, and asserts the result and the requests that were made.
2. **The conformance suite: `taratest.CheckProvider(t, provider, cases, identity)`.** Every plugin must pass it. It checks mechanically: declarations are valid; schemas are objects with `additionalProperties: false`; an unknown argument is refused without a request; a 401 or 403 becomes `ErrMaybeExpired`; a 500 whose body holds a marker string produces an error that does not contain the marker; a broken connection is passed on unchanged; no tool asks for an endpoint that is not agent-readable; requests name the subject and never the principal; results stay under the limit; and the service methods (`Liveness`, `Refresh`, `CompleteLogin`, `Current`, `Switch`, `ListActors`) classify statuses as the table above says. It cannot check statelessness of the code itself, the absence of goroutines and file access, or the choice of fields: a reviewer reads the plugin for those.
3. **One integration test against the fake portal** through a real `tara.Core`: login, a call as the principal, a call as a represented person. This is the only level that needs `testutil/fakeportal` to know the portal's routes.

The dashboard and the router are tested the other way round: against `taratest.FakeBroker`, which stands in for the whole core. They never need a portal, real or fake.

## Adding a service: checklist

1. `docs/<name>-portal.md`: the measured login chain, endpoints, statuses.
2. The endpoints table; keep out of it everything that must never be reachable.
3. `Service` methods with the status mapping.
4. `IdentityService`, if the portal has representation.
5. Tools: schema, description, projection.
6. Unit tests, `CheckProvider`, one integration test with routes added to the fake portal.
7. Add the constructor to the service list in `daemon` (`productionDeps`).
8. A rehearsal against the real portal with a separate state directory.

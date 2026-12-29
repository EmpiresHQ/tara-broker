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
    core -- "calls: CompleteLogin, optional Refresh, Liveness,<br/>Current, Switch, ListActors, tool handlers" --> plugin
    plugin -- "Do(declared endpoint)" --> client
    client --> core
    core -- "HTTP with the session's cookies" --> portal
```

The shared test boundaries are

| Boundary | Interface | Real implementation | Mock |
| --- | --- | --- | --- |
| router and dashboard → core | `tara.Broker` | `tara.Core` | `taratest.FakeBroker` |
| plugin → core | `tara.Client` | the session's client inside `tara.Core` | `taratest.FakeClient` |

A portal implements service.Plugin. An identity provider implements authn.Provider and is exercised against authntest.Runtime. The core owns both transports.

## What a plugin provides

| Piece | Interface | Required |
| --- | --- | --- |
| Name, title, origin, declared endpoints | `tara.Service` | yes |
| Manifest, binding callbacks, cookie rules, session policy, landing rule, constant headers and CSRF pair | `service.Plugin` | yes |
| CompleteLogin and Liveness | `tara.Service` | yes |
| Refresh | `tara.Refresher` | Renew only |
| VerifySelf | `tara.SelfVerifier` | self-only portals requiring an explicit current-person check |
| `Current`, `Switch`, `ListActors` | `tara.IdentityService` | only if the portal lets one person act for others |
| Tools | `service.Provider` | yes, at least one |

## When the core calls the plugin

| Method | When | Client mode | Subject of the session at that moment |
| --- | --- | --- | --- |
| Name, Title, Origin, Endpoints, Tools, Manifest | construction and immutable reads | — | — |
| Prepare, provider.Run, Finalize | once per successful attempt | scoped authentication | unpublished |
| CompleteLogin | after finalization | service | verify principal |
| Liveness | recovery, Probe or expiry confirmation | service | unknown |
| Refresh | Renew before expiry | service | unknown |
| VerifySelf | completion, recovery and before a self-only operation | service | must equal enrolled owner |
| `Current` | at the start of every agent operation; after a switch; at the end of an operation while the session is flagged unsettled | service | this is what it finds out |
| `Switch` | when `Current` is not the wanted actor | service | not the wanted actor |
| `ListActors` | after login, after recovery, on "rediscover" | service | verified to be the principal |
| a tool's `Handler` | inside an agent operation | agent | verified to be `op.Subject` |
| a confirmed tool's read `Handler` | before the confirmation check | agent, read-only | verified to be `op.Subject` |
| a confirmed tool's `Dispatch` | after the broker validated and consumed the one-time id | agent, one named write | verified to be `op.Subject` |

## What the core guarantees to a plugin

1. **One call at a time per session.** Everything done on a published session — tool handlers, `Liveness`, `Refresh`, `Current`, `Switch`, `ListActors` — runs one after another, and no two portal requests of one session overlap. The declaration methods (`Name`, `Title`, `Origin`, `Endpoints`, `Tools`, `Manifest`) can be called at any time from any goroutine and must return the same values every time. `CompleteLogin` runs on a new session that nothing else uses yet; it may overlap with work on the old session. A stateless plugin needs no locking.
2. **The scoped client is the only portal transport.** The broker controls headers, Origin, cookies, limits, authorization and redirect refusal. The attempt runtime alone handles declared authentication redirects. For an endpoint declaring `MultipartJSONPart`, the core checks the raw UTF-8 JSON body against the size limit and validator, wraps it as the single `application/json` part with that name, generates the boundary and request `Content-Type`, and refuses a plugin-supplied `Content-Type`; no files or other parts are sent.
3. **`op.Subject` is verified.** When a tool handler runs, the core has just read from the portal that the session resolves to `op.Subject`.
4. **A deadline.** The `ctx` of a tool handler and of actor discovery ends before the session's refresh reserve. `Liveness`, `Refresh` and `CompleteLogin` get a context limited to one request timeout. `Switch` gets a context that neither the caller nor a shutdown can cancel, with its own timeout. The client refuses requests once the operation is over, whatever `ctx` the plugin passes.
5. **Arguments are passed through untouched.** `args` is exactly what the agent sent; the core does not validate it.
6. **Persistence is the core's job.** Cookies, expiry, the captured landing secret and the actor cache are stored by the core. A plugin stores nothing.
7. **Declared portal headers are the core's job.** If a portal declares the supported landing rule (`/auth`, `TabId` into `tabId`), the core captures the secret once from the first successful landing on that exact path and portal origin, stores it and its canonical origin with the session, sends it only to that origin, and never sends it to a changed origin or port at completion or recovery. A plugin never sees the value, cannot set or override the header, and must not put it in logs, errors or results. Callback URLs and logs drop the whole query when it carries a protected value; every response is filtered with all values seen in the attempt, JSON is decoded before comparison so escaped strings and keys are caught, and an unremovable echo fails closed with a fixed error. The declared constant header `currentLanguage: et` is also sent by the core to the declaring portal origin only, and only that exact constant declaration is accepted; caller-supplied copies are removed before checking the destination. A login with the declared landing value missing, repeated, malformed or invalid fails with the fixed message `the portal did not return the required login landing value` before Finalize. A portal may also declare a CSRF pair (`CSRF.Cookie`, `CSRF.Header`): the core persists that optional cookie with the session and fills the header itself only on an endpoint with `AgentWriteTool`, only to the exact bound portal origin, from the same cookie snapshot as the request. Login, reads and renewal work without the cookie; a named write without it is refused before dispatch with `not_connected: log in again through the dashboard` and the session stays connected. A plugin cannot set or override that header during login or session use, never sees its value, and the value is filtered from login and session responses (including response headers in any casing, redirects and block logs), logs, audit and errors; the login transport reserves the header but does not add it to login requests. Block warning logs never contain an unfiltered response header value. Portals that declare nothing keep their previous behavior, including their own response headers.

## What a plugin guarantees to the core

1. **Stateless between calls.** No fields that change after construction: no cached personal code, no cached expiry, no "current actor". Everything a method needs comes from its arguments or from the portal.
2. **Only declared endpoints, only through the client.** No `net/http` client of its own, no other network access, no file access, no goroutines, no timers.
3. **Effects follow tool authority.** Read endpoints require AgentReadable and any OnlyTool match. A write requires the exact AgentWriteTool, Write and an execution-time grant. A `DELETE` endpoint is a named write only: it has StateChanging, no body, and is never retried. A write declaring `MultipartJSONPart` supplies only JSON in `Request.Body`, never sets the boundary or `Content-Type`, and is never retried after an unclear result. No generic SAVE mode or undeclared DELETE operation. Validate shared paths by exact payload. Only the reviewed E11 acknowledgment is a read-grant effect. Release the client on return.
4. **Patient scope comes from verified identity.** Derive patient IDs from verified portal context. An explicit clinic, thread or action ID is a target that must be checked for membership. Reject uncertain scope or roles.
5. **Strict arguments.** Every handler starts with `service.DecodeArgs`; an unknown argument is `bad_request` and no request is sent. For a confirmed tool the broker removes `confirm` and `confirmation_id` before calling `Handler` and `Dispatch`, and the published schema adds those two shared fields. A confirmed tool returns `service.Preview{Preview,State}` (State is opaque `[]byte` copied verbatim, compared exactly and kept in broker memory only, never serialized) or `service.Choices` from its read handler; its Dispatch performs exactly one named mutation after the broker has checked the fresh state and consumed the id. Existing write tools without `Confirmed` behave as before.
6. **The status mapping below, without exceptions.**
7. **Nothing from a response body in an error.** Error messages are fixed strings written in the plugin, plus at most a status code. A 2xx with an empty or non-JSON body is accepted only on an endpoint declaring `AcceptAny2xx`; an accepted write whose follow-up state read fails returns `service.WriteResult` with status `"accepted"` and no state, never an error or `delivery_unknown`.
8. **Bounded projected results.** Use contracts §7 whole-item paging and explicit delivery receipts. Never log clinical content, stored inputs or authentication data, including any landing value or portal header.
9. **`Liveness` is the authority on expiry.** It returns `tara.ErrExpired` only when the portal's own session check says the session is dead.
10. **`Current` is cheap and safe to repeat.** It is called several times per operation.

## Status mapping

Apply the table to ordinary reads and service operations. Require authenticated evidence even on 200. Explicit anonymous flags or null user may establish expiry. Missing fields are malformed. For a dispatched mutation preserve confirmed delivery, partial follow-up or unknown outcome under contracts §7. Once a named write has left the process, a 5xx status, a firewall block page or header, a lost required cookie and a broken connection are `delivery_unknown` from `Do` with exactly one dispatch, instead of `blocked` or an expiry sentinel; session cleanup still runs. A handler that already holds an accepted first receipt may turn a later `delivery_unknown` into a partial receipt. Never replay a mutation after a lost response or failed identity check. New portal write tools use `tara.PortalUnknownMessage` (“delivery unknown, check on the portal before sending again”); clinical conversation tools keep the conversation advice. A new portal write may return `service.WriteResult`: status `"sent"` with an optional plain observed state, or `"accepted"` (accepted, but the state could not be read again) with no state when the write was accepted and the later state read failed; an accepted result carrying state is invalid, and that later read never turns the accepted write into an error or `delivery_unknown`. A 2xx with an empty or non-JSON body is accepted only on endpoints that declare `AcceptAny2xx`; undeclared endpoints keep their existing tool rules (with the existing measured health cancellation empty-204 and perearst24 conservative empty/JSON rules still rejecting non-JSON), and a lost response or 5xx after a named write is still `delivery_unknown` with exactly one dispatch.

| Situation | In `Liveness` | In `Switch` | Everywhere else |
| --- | --- | --- | --- |
| 2xx | expiry | `SwitchApplied` | result |
| 401 | `tara.ErrExpired` | `SwitchAmbiguous` + `tara.ErrMaybeExpired` | `tara.ErrMaybeExpired` |
| 403 | `tara.ErrMaybeExpired` | `SwitchAmbiguous` + `tara.ErrMaybeExpired` | `tara.ErrMaybeExpired` |
| the portal's "not this identity" answer (health: 404) | — | `SwitchDenied` | — |
| 404 (not the identity refusal) | upstream | — | `resource_denied` |
| request rejected as malformed (400, 406, 415) | upstream | `SwitchProtocol` | upstream |
| 429 | upstream | `SwitchAmbiguous` + upstream | upstream |
| 5xx, or an error from `Client.Do` | upstream (the error from `Do` unchanged) | `SwitchAmbiguous` + that error | upstream (the error from `Do` unchanged); `delivery_unknown` for a named write after dispatch |

"upstream" means `tara.Errf(tara.CodeUpstream, ...)`. The core turns `ErrMaybeExpired` into either "not connected" (if `Liveness` confirms) or `resource_denied`.

## Testing a plugin

1. Exercise every typed tool against taratest.FakeClient with exact endpoint, actor and payload checks. Include refusal, oversized result and secret-marker cases.
2. Run TestConformance via taratest.CheckProvider. Cover every tool, named write, effect and applicable identity and maintenance strategy. Provider packages run authntest.CheckProvider with no network.
3. Run TestPortalLifecycle via taratest.CheckPortal and a plugin-local fake using testutil/fakeportal.Transport. Test each advertised login, calls, permitted switching, expiry, rotation, recovery and disable. Never skip either kit.

## Adding a service: checklist

1. Scaffold a folder with `go run ./internal/portalgen new -dir health/providers/example -id example -flow native`. Record approved origins, identity evidence, side effects, time bounds, limits and unsupported features in its README.
2. Implement Plugin, Manifest, binding to an existing provider, declared endpoints, scope verification and closed typed tools in the folder. Use a separate provider package for a new authentication protocol. Keep all transport, clocks, files and secrets in the broker.
3. Add synthetic fixtures, local fake, unit, conformance and lifecycle tests. Reject arbitrary resources, ambiguous patients and unsafe retries. Document every write and test it only against a fake.
4. Remove portal.pending after proof, run `go run ./internal/portalgen generate`, review the generated catalog and run the repository gate. Only catalog/providers_gen.go changes outside the folder for a new portal on an existing provider.
5. Require source and evidence review. Never load untrusted Go. SENIOR and owner handle authorized rehearsal. The owner initiates any first live send.

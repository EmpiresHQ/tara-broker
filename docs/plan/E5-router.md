# E5. Router (MCP)

**Executor: CODER.** Package `router`: authentication of agents, grants, the three meta-tools, audit. Read contracts sections 3, 7, 8, 10 and 11.

The router never talks to a portal and never touches a session. Everything goes through `tara.Broker`. **All tests in this epic use `taratest.FakeBroker`** (EM-T1): no core, no fake portal. The real core meets the router only in E7's end-to-end test.

Depends on: E2, EM-T1, E4-T1 (`service.Provider`).

## Types used across the tasks

```go
package router

type Options struct {
	Broker   tara.Broker
	Store    *store.Store
	Services []service.Provider
	Clock    tara.Clock
	Hosts    []string     // Host header values this endpoint answers to
	Logger   *slog.Logger
}

type Router struct{ /* unexported */ }

func New(opt Options) (*Router, error)
// Handler serves the MCP endpoint. Mount it at "/mcp".
func (r *Router) Handler() http.Handler

// agent is who a request comes from, resolved from its token.
type agent struct {
	tokenID int64
	label   string
	hash    []byte
	grants  []store.Grant
}
```

For tests, a provider with two tiny tools is defined once in `router/testprovider_test.go`: `echo` (argument `text` string; returns `{"text":..., "as": op.Subject.ID}`) and `big` (argument `n` integer; returns a string of `n` bytes). It needs no endpoints: its `Endpoints()` returns one dummy GET endpoint and its handlers do not use the client.

---

## E5-T1. Tokens

**Goal:** turn a bearer token into an agent with its grants.

**Files:** `router/token.go`, `router/router.go`, `router/token_test.go`, `router/testprovider_test.go`. Delete `router/doc.go` after moving its comment (keep `router/deps.go` until E5-T3).

**Do**
1. `router.go`: `Options`, `Router`, and a `New` that only checks that `Broker`, `Store` and `Clock` are set and that `Hosts` is not empty.
2. ```go
   // resolve finds the agent for a bearer token. Unknown or revoked: ok is false.
   func (r *Router) resolve(token string) (a agent, ok bool, err error)
   // reload reads the agent's token and grants again by hash. A revoked or
   // deleted token: ok is false.
   func (r *Router) reload(a agent) (fresh agent, ok bool, err error)
   ```
3. `resolve` rejects, without a database lookup, any string that does not start with `tb_` or is not exactly 46 characters long. It hashes with `tara.HashAgentToken`, calls `store.FindToken(hash)` (which returns only tokens that are not revoked) and `store.GrantsOf`.
4. `reload` calls `store.FindToken(a.hash)` and `store.GrantsOf` again.

**Tests:** `TestResolveValid`, `TestResolveRevoked`, `TestResolveUnknown`, `TestResolveMalformedSkipsDatabase` (wrong prefix, wrong length), `TestReloadAfterRevoke`.

**Accept:** `go test -race -count=1 ./router/`

## E5-T2. Authorisation rules

**Goal:** pure functions that decide what an agent may see and do. No HTTP, no MCP.

**Files:** `router/authz.go`, `router/authz_test.go`.

**Do**
1. ```go
   // mayUse reports whether the agent has at least one grant for the service under this principal.
   func (a agent) mayUse(service, principalID string) bool
   // mayActAs reports whether the agent may act as actorID. actorID "" means the principal.
   func (a agent) mayActAs(service, principalID, actorID string) bool
   // visibleActors filters all down to the ones the agent is granted.
   func (a agent) visibleActors(service, principalID string, all []tara.KnownActor) []tara.KnownActor
   ```
2. A grant matches only when its `PrincipalID` equals the service's current principal id. `principalID == ""` (never logged in) matches nothing.
3. `mayActAs` with `actorID == ""` checks for a grant whose `ActorID` equals `principalID`.

**Tests:** table tests: no grants; grant for the principal only; grant for one child only (may not act as the principal or the other child); grants under an old principal do not match a new one; empty principal; `visibleActors` keeps the order.

**Accept:** `go test -race -count=1 ./router/`

## E5-T3. HTTP layer

**Goal:** an HTTP handler that authenticates every request before MCP sees it.

**Files:** `router/http.go`, `router/http_test.go`, `router/router.go`. Delete `router/deps.go`.

**Do**
1. `New` now also creates `r.server = mcp.NewServer(&mcp.Implementation{Name: "tara-broker", Version: "1"}, nil)` (no tools in this task).
2. `Handler()` returns a chain, outermost first:
   1. **Host check.** The request's `Host` header must equal one of `Options.Hosts` (case-insensitive). Otherwise 403.
   2. **Origin check.** If the request has an `Origin` header, it must be exactly `http://` + the request's `Host`. Otherwise 403.
   3. **Method.** Only `POST`. Anything else: 405.
   4. **Bearer token.** Header `Authorization: Bearer <token>`. Missing, malformed or unknown: 401 with header `WWW-Authenticate: Bearer` and an empty body; add 1 to `r.unauthenticated` (an `atomic.Int64`); write nothing to the store. A store error: 503.
   5. Put the resolved `agent` into the request context under a private key type.
   6. The MCP handler:
      ```go
      mcp.NewStreamableHTTPHandler(
      	func(*http.Request) *mcp.Server { return r.server },
      	&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true},
      )
      ```
3. ```go
   // agentFrom returns the agent of the request a tool call belongs to.
   func (r *Router) agentFrom(ctx context.Context, req *mcp.CallToolRequest) (agent, error)
   ```
   First look in `ctx` for the value of step 5. If it is absent, and `req != nil && req.Extra != nil`, take the token from `req.Extra.Header.Get("Authorization")` and `resolve` it. If neither works: `tara.Errf(tara.CodeDenied, "unauthenticated")`.

Before writing, run `go doc github.com/modelcontextprotocol/go-sdk/mcp StreamableHTTPOptions` and `go doc github.com/modelcontextprotocol/go-sdk/mcp RequestExtra`. If `Stateless`, `JSONResponse` or `RequestExtra.Header` is missing, stop and write to `QUESTIONS.md`.

**Tests** (`httptest.NewServer`; the SDK's client: `mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil)` connected with `&mcp.StreamableClientTransport{Endpoint: url + "/mcp", HTTPClient: <client whose RoundTripper adds the Authorization header>}`; put the test server's host:port into `Options.Hosts`)
- `TestNoTokenIs401`, `TestBadTokenIs401`, `TestRevokedTokenIs401`.
- `TestUnauthenticatedIsCountedNotStored`: `r.unauthenticated` grew; the audit table is empty.
- `TestWrongHostIs403`, `TestCrossOriginIs403`, `TestSameOriginAllowed`, `TestGetIs405`.
- `TestInitializeWithToken`: the SDK client connects and `ListTools` returns an empty list.

**Accept:** `go test -race -count=1 ./router/`

## E5-T4. Tool registration, `list_services`, `describe_service`

**Goal:** the three tools exist; two of them work.

**Files:** `router/tools.go`, `router/tools_meta.go`, `router/tools_meta_test.go`, `router/router.go`, `router/http_test.go` (change `TestInitializeWithToken` to expect exactly the three names).

**Do**
1. Register each tool with the **low-level** API, so that our own code validates the arguments and shapes the errors:
   ```go
   r.server.AddTool(&mcp.Tool{
   	Name:        "describe_service",
   	Description: "...",
   	InputSchema: json.RawMessage(`{"type":"object","properties":{"service":{"type":"string","description":"the service name from list_services"}},"required":["service"],"additionalProperties":false}`),
   }, r.handleDescribe)
   ```
   Handlers have the type `func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error)`. The raw arguments are `req.Params.Arguments` (a `json.RawMessage`). Schemas:
   - `list_services`: `{"type":"object","properties":{},"additionalProperties":false}`
   - `call`: properties `service` (string), `tool` (string), `args` (object), `as` (string); required `service`, `tool`; `additionalProperties: false`.
2. Two helpers used by all three handlers:
   ```go
   func okResult(v any) (*mcp.CallToolResult, error)   // marshals v; Content = one TextContent with the JSON
   func errResult(err error) (*mcp.CallToolResult, error) // IsError true; text = string(tara.CodeOf(err)) + ": " + message
   ```
   For a `*tara.Error` the message is its `Msg`; for any other error it is `"internal error"`. Both helpers return a nil Go error: a handler **never** returns a non-nil error.
3. Arguments are decoded with `service.DecodeArgs` into private structs (`describeArgs{Service string}`; `callArgs{Service, Tool string; Args json.RawMessage; As string}`). After decoding `call`: `service` and `tool` must be non-empty; `args` empty becomes `{}`; `args` that is not a JSON object (first non-space byte is not `{`) → `bad_request`.
4. A helper for audit rows of things that are not portal operations:
   ```go
   func (r *Router) auditEvent(a agent, kind, service, tool, requestedActor, outcome string)
   ```
   It calls `store.AuditEvent` and returns its error. Every handler starts with `if !r.opt.Store.Healthy()` → `errResult(tara.Errf(tara.CodeStorage, "storage unavailable"))`, and a handler whose `auditEvent` fails answers `storage_failed: audit unavailable` instead of its data.
5. `list_services`: `agentFrom`. For each provider read `Broker.Status`. Include the service only if `a.mayUse(name, principalID)`. `actors` are `a.visibleActors(Broker.Actors(name))`, each as `{"id","name","relation"}`. `state` is the `tara.State` string. Then `auditEvent(a, "call", "", "list_services", "", "ok")`.
6. `describe_service`: unknown service, or one the agent may not use → `errResult(tara.Errf(tara.CodeDenied, "no access to this service"))` (the same for both, so names are not disclosed) and `auditEvent(a, "denied", name, "describe_service", "", "denied")`. Otherwise the tools with `name`, `description`, `input_schema` (embedded as JSON, not as a string) and `output_schema` when the tool has one; `auditEvent(... "call" ... "ok")`.
7. `call` is registered with a handler that returns `errResult(tara.Errf(tara.CodeBadRequest, "not implemented"))` until E5-T5.

**Tests** (`FakeBroker` with one service, principal `P`, children `A` and `B`; tokens created directly in the store)
- `TestListServicesFiltersByGrant`: a token for `A` sees the service and only `A`.
- `TestListServicesHidesUngranted`: a token with a grant under another principal sees an empty list.
- `TestListServicesWritesAudit`.
- `TestDescribeService`: `input_schema` is a JSON object in the answer, not a string.
- `TestDescribeUnknownEqualsDenied`: identical text for an unknown service and an ungranted one.
- `TestDescribeBadArguments`: `{"service":1}`, `{"zz":1}`, `{"Service":"health"}` and `{"service":null}` → text starts with `bad_request: `; each writes one audit row of kind `denied` with outcome `bad_request`.
- `TestStorageFailureRefusesAllTools`: close the store → all three tools answer `storage_failed: ...`.
- `TestHandlerNeverReturnsGoError`.

**Accept:** `go test -race -count=1 ./router/`

**Do not** register the services' own tools with the MCP server. Agents see exactly three tools. Do not use the generic `mcp.AddTool` function: it validates arguments itself and produces its own error text.

## E5-T5. `call`

**Goal:** run a service tool for an agent, with authorisation re-checked at execution time and an audit row around it.

**Files:** `router/tools_call.go`, `router/tools_call_test.go`, `router/tools.go` (remove the stub).

**Do** — `handleCall`, in this order:
1. `agentFrom`; decode and check the arguments (E5-T4 step 3).
2. Find the provider and read `Broker.Status`. Unknown service, or `!a.mayUse(service, principalID)` → `denied: no access to this service`; `auditEvent(a, "denied", service, tool, as, "denied")`; stop.
3. Find the tool. Unknown → `bad_request: unknown tool`; `auditEvent(... "denied" ... "bad_request")`; stop.
4. `!a.mayActAs(service, principalID, as)` → `denied: not allowed to act as this identity`; `auditEvent(... "denied" ... "denied")`; stop. No call to the broker.
5. `var auditID int64` — a local variable written only inside `Authorize` and read only inside `Finish`. Both run on the same worker goroutine, one after the other, so there is no race; do **not** read `auditID` anywhere else — in particular not after `Run` returns.
6. Call `Broker.Run(ctx, service, as, hooks, fn)` with:
   - `fn(ctx, op)` = `tool.Handler(ctx, op, args)`.
   - `hooks.Reject(err)`: `auditEvent(a, "denied", service, tool, as, string(tara.CodeOf(err)))`. The broker calls it exactly once for an operation that never reaches `Authorize` (not connected, queue full, gave up while queued, session gone), so this is the only place where such a call is audited.
   - `hooks.Authorize(principal)`:
     1. `fresh, ok, err := r.reload(a)`. `err != nil` → `tara.Errf(tara.CodeStorage, "could not check the token")`. `!ok` (revoked meanwhile) or `!fresh.mayActAs(service, principal.ID, as)` → `auditEvent(a, "denied", service, tool, as, "denied")` and return `tara.Errf(tara.CodeDenied, "not allowed to act as this identity")`.
     2. `id, err := store.AuditBegin(store.AuditRow{At: now, Agent: a.label, Service: service, Tool: tool, RequestedActor: as})`. Error → `tara.Errf(tara.CodeStorage, "audit unavailable")`. Else `auditID = id`; return nil.
   - `hooks.Finish(subject, result, err)`:
     1. If `err == nil`: build the envelope `{"subject":{"id","name"},"data":result}` and marshal it. A marshal error → `err = tara.Errf(tara.CodeUpstream, "result could not be encoded")`. Longer than `tara.ResultLimit` → `err = tara.Errf(tara.CodeUpstream, "result too large")`. In both cases `result = nil`. Otherwise `result` becomes the marshalled bytes (`json.RawMessage`).
     2. `outcome := "ok"`, or `string(tara.CodeOf(err))` when `err != nil`.
     3. `store.AuditFinish(auditID, outcome, subject.ID, now)`. If it fails: return `nil, tara.Errf(tara.CodeStorage, "audit unavailable")` — the data is withheld.
     4. Return `result, err`.
7. After `Run` returns: `err != nil` → `errResult(err)`. Write **no** audit row here: by the contract of `RunHooks`, exactly one of `Reject`, a failing `Authorize`, or `Finish` has dealt with it (or will: when the agent gave up while the operation was running, `Finish` runs later on the worker).
8. `err == nil` → `&mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(result.(json.RawMessage))}}}`.
9. Never store or log `args`.

**Tests**
- `TestCallAsPrincipal`, `TestCallAsChild` (the answer's `subject.id` is the child).
- `TestCallUngrantedActorDenied`: `FakeBroker.Calls()` contains no `Run`; one audit row, kind `denied`.
- `TestCallUnknownTool`, `TestCallUnknownServiceEqualsDenied`.
- `TestCallArgsMustBeObject`: `"args":[1]` → `bad_request`.
- `TestCallWritesAuditBeginAndFinish`: exactly one row, kind `call`, outcome `ok`, `verified_actor` set, `finished_at` set.
- `TestCallAuditOutcomeOnToolError`: make the tool return `tara.Errf(tara.CodeResourceDenied, "x")` → that outcome; the answer text is `resource_denied: x`.
- `TestRevokedWhileQueued`: `release := broker.BlockRun()`; start the call; wait until `broker.Calls()` contains the `Run` (otherwise the revocation could land before authentication and give a 401); revoke the token in the store; `release()` → `denied`; the tool handler never ran; one audit row of kind `denied`.
- `TestGrantRemovedWhileQueued`: same with the grant removed. The store has no method for that; the test deletes the row with a raw statement through a helper in `router/export_test.go`.
- `TestExactlyOneAuditRowPerCall`: a table over: success; tool error; not connected; queue full (`FailNext("Run", ...)`); caller gave up while queued (`BlockRun`, cancel the request, release); unknown actor → in every case the audit table gains exactly one row.
- `TestCallNotConnected`: broker state `not_connected` → text starts with `not_connected: `; one audit row, kind `denied`, outcome `not_connected`.
- `TestCallResultTooLarge`: tool `big` with `n` above the limit → `upstream_failure: result too large`; the audit outcome is `upstream_failure`, not `ok`.
- `TestArgsNotInAudit`: call `echo` with text `ZZZTOP`; no audit column of any row contains it.
- `TestAuditFinishFailureWithholdsData`: close the store from inside the tool handler → the answer is `storage_failed: ...` and does not contain the tool's output.
- `TestConcurrentCallsNoRace`: 20 parallel calls, run with `-race`.

**Accept:** `go test -race -count=1 ./router/`

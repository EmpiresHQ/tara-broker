# EM. Mocks and the plugin harness

**Executor: CODER.** Package `tara/taratest`: test doubles for both boundaries of the core, and the conformance suite every service plugin must pass. Read `docs/service-contract.md` and contracts sections 5 to 8 first.

Why this epic exists: with these mocks the dashboard and the router are tested without any core or portal, and a plugin's tools are tested without any core or network. That lets E5, E6 and the plugin work proceed independently of the rest of E3.

Order: EM-T1 right after E3-T1. EM-T2 right after EM-T1 (E3-T6 uses what it adds to `tara`). EM-T3 after E4-T1.

Nothing in this package is used by production code. `scripts/check-imports.sh` fails if a non-test file outside `tara/taratest/` imports `tara/taratest`.

---

## EM-T1. `FakeBroker`

**Goal:** a scriptable stand-in for `tara.Broker` (contracts section 8).

**Files:** `tara/taratest/broker.go`, `tara/taratest/broker_test.go`, `scripts/check-imports.sh` (add the rule above).

**Do**
1. ```go
   package taratest

   // FakeBroker implements tara.Broker in memory. All methods are safe for concurrent use.
   type FakeBroker struct{ /* unexported */ }

   func NewFakeBroker(services ...FakeService) *FakeBroker

   type FakeService struct {
   	Name, Title string
   	State       tara.State   // "" means tara.StateDisabled
   	Principal   *tara.Actor
   	Actors      []tara.KnownActor
   	Client      tara.Client  // handed to tool handlers inside Run; may be nil
   }

   // --- controls for tests
   func (b *FakeBroker) SetStatus(st tara.Status)                      // replaces the whole status of st.Service
   func (b *FakeBroker) SetActors(service string, a []tara.KnownActor)
   func (b *FakeBroker) SetLogin(service string, v tara.LoginView)
   func (b *FakeBroker) SetClient(service string, c tara.Client)
   // FinishLogin makes the current login attempt succeed: state connected, principal set, view "done".
   func (b *FakeBroker) FinishLogin(service string, principal tara.Actor)
   // FailLogin makes it fail: state not_connected, view "failed" with msg.
   func (b *FakeBroker) FailLogin(service, msg string)
   // FailNext makes the next call of the named method return err. method is the
   // Go method name: "Enable", "Disable", "BeginLogin", "Run", "Rediscover", "Actors", "Status".
   func (b *FakeBroker) FailNext(method string, err error)
   // BlockRun makes Run wait, after it was called and before authorize, until release is called.
   func (b *FakeBroker) BlockRun() (release func())
   func (b *FakeBroker) Calls() []Call
   func (b *FakeBroker) ResetCalls()

   type Call struct {
   	Method  string // "Enable", "Run", ...
   	Service string
   	By      string            // Enable and Disable only
   	ActorID string            // Run only
   	Login   tara.LoginOptions // BeginLogin only
   }
   ```
2. Behaviour of the `tara.Broker` methods:

   | Method | Behaviour |
   | --- | --- |
   | `Statuses` | one `tara.Status` per service, in construction order |
   | `Status` | unknown service → `tara.Errf(tara.CodeBadRequest, "unknown service")` |
   | `Enable` | `disabled` → `not_connected` with reason `never`; otherwise no change |
   | `Disable` | any state → `disabled`; the login view is cleared; the principal and the actors stay |
   | `BeginLogin` | state must be `not_connected` or `logging_in`, else `CodeBadRequest`; the method must be one of the two constants, else `CodeBadRequest`; Mobile-ID needs `Phone` and `IDCode`, else `CodeBadRequest`. State → `logging_in`; view → `{AttemptID: "attempt-N", Method: opt.Method, State: "pending"}` with N counting from 1 |
   | `Login` | the current view; zero value when none |
   | `CancelLogin` | `logging_in` → `not_connected`, view cleared; in any other state nothing happens |
   | `Run` | The same order of events as the real core (contracts section 8, `RunHooks`): **(a)** not `connected` → call `hooks.Reject` and return `CodeNotConnected`. **(b)** If `BlockRun` is active, wait here for `release` or for the caller's `ctx`; if `ctx` ends first → `hooks.Reject`, return `CodeTimeout` (this models a queued operation). **(c)** `hooks.Authorize(principal)`; an error is returned as is; `Finish` is not called. **(d)** Resolve the actor: `""` means the principal; an id that is not the principal and not in the service's actors, or is there with `SwitchNo`, gives `CodeActorRefused` — `fn` is skipped and step (f) follows with a zero subject and a nil result. **(e)** Call `fn(opCtx, &tara.Op{Client: <the service's Client>, Subject: <the actor>, Principal: <principal>, Now: <2026-01-01T12:00:00Z>})`, where `opCtx` is `context.Background()` with a 30 s timeout — **not** the caller's `ctx`; recover a panic as `tara.Errf(tara.CodeUpstream, "internal error")`. **(f)** `hooks.Finish(subject, result, err)` once; what it returns is what `Run` returns. The fake holds none of its own locks while it waits, calls a hook or calls `fn` |
   | `Actors` | the list as set |
   | `Rediscover` | not `connected` → `CodeNotConnected`; otherwise records the call and does nothing |

3. Every method records a `Call` before doing anything else, including calls that fail.
4. `FailNext` is checked right after recording.

**Tests:** one test per row of the table; `TestFailNextIsOneShot`; `TestBlockRun` (a `Run` in a goroutine has not called `Authorize` until `release`); `TestBlockRunCallerGivesUp` (`Reject` once, `CodeTimeout`, no `Authorize`); `TestRunHooksOrder` (`Authorize`, `fn`, `Finish`, each once; `Reject` never); `TestRejectWhenNotConnected`; `TestAuthorizeErrorSkipsFinish`; `TestActorRefusedGoesThroughFinish`; `TestFnGetsOwnContext` (cancelling the caller's `ctx` inside `fn` does not cancel `fn`'s); `TestFinishReplacesResult`; `TestCallsRecorded`; and a compile-time check `var _ tara.Broker = (*FakeBroker)(nil)`.

**Accept:** `go test -race -count=1 ./tara/taratest/`

**Do not** make the fake smarter than the table: no refresh, no expiry, no queue. Tests set the state they need.

**Keeping the fake honest.** E3-T9 adds `tara/broker_contract_test.go`: the same table of hook-order cases (`TestRunHooksOrder`, `TestRejectWhenNotConnected`, `TestAuthorizeErrorSkipsFinish`, `TestActorRefusedGoesThroughFinish`) run against the real `*tara.Core`. If the core and the fake ever disagree about the order of hooks, one of the two files fails.

## EM-T2. Request rules and `FakeClient`

**Goal:** the request rules of contracts section 5 as one exported function, and a fake `tara.Client` that applies them.

**Files:** `tara/check.go`, `tara/check_test.go`, `tara/taratest/client.go`, `tara/taratest/client_test.go`.

**Do**
1. `tara/check.go`:
   ```go
   func ValidateService(def Service, allowInsecureHTTP bool) error
   func CheckRequest(endpoints []Endpoint, agentMode bool, req Request) (ep Endpoint, path string, err error)
   ```
   Implement the "Declaration rules" and the "Request rules" table of contracts section 5 exactly: the same rules, the same order, the same messages.
2. `tara/taratest/client.go`:
   ```go
   type FakeClient struct{ /* unexported */ }

   // NewFakeClient builds a client for def's endpoints. agentMode as in tara.CheckRequest.
   func NewFakeClient(def tara.Service, agentMode bool) *FakeClient

   // On sets the answer for an endpoint name: every request to it gets this status and body.
   func (c *FakeClient) On(endpoint string, status int, body string) *FakeClient
   // FailTransport makes requests to an endpoint fail as a broken connection does:
   // a *tara.Error with CodeUpstream that wraps tara.ErrTransport.
   func (c *FakeClient) FailTransport(endpoint string) *FakeClient
   // OnFunc sets a function that answers requests to an endpoint.
   func (c *FakeClient) OnFunc(endpoint string, fn func(req tara.Request) (*tara.Response, error)) *FakeClient
   // Default sets the answer for endpoints that have none. Without it they answer 599.
   func (c *FakeClient) Default(status int, body string) *FakeClient
   // Requests returns every request that passed the rules, in order.
   func (c *FakeClient) Requests() []tara.Request
   // Refused returns every request that the rules rejected.
   func (c *FakeClient) Refused() []tara.Request
   func (c *FakeClient) Do(ctx context.Context, req tara.Request) (*tara.Response, error)

   // NewOp builds the Op a tool handler receives. It panics if c is not an
   // agent-mode client.
   func NewOp(c *FakeClient, subject, principal tara.Actor) *tara.Op
   ```
   `Do`: if `ctx` is already done, return `tara.Errf(tara.CodeTimeout, "deadline reached")`. Run `tara.CheckRequest`; on error record the request under `Refused` and return the error. Otherwise record a deep copy of it under `Requests` and produce the configured answer. Then apply to that answer — whether it came from `On`, `Default` or `OnFunc` — the same rules as the real client ("What `Client.Do` returns", contracts section 5): a 3xx status is `tara.Errf(tara.CodeUpstream, "unexpected redirect")`; a body longer than the response limit is `CodeUpstream`; every other status is returned as a response with a nil error. An error returned by an `OnFunc` function that is not a `*tara.Error` is wrapped as `CodeUpstream`. `Requests` and `Refused` return copies. `NewOp` sets `Now` to 2026-01-01T12:00:00Z.

**Tests:** `tara/check_test.go`: a table for `ValidateService` (one bad declaration per rule) and for `CheckRequest` (one case per row of the table, a path argument `..`, plus `TestPathEscaping`: value `a/b+c` gives path segment `a%2Fb+c`). `client_test.go`: `TestOn`, `TestOnFunc`, `TestDefault599`, `TestRefusedIsRecorded`, `TestAgentModeRefusesNonReadable`, `TestCancelledContext`, `TestRedirectIsError`, `TestOversizedBodyIsError`, `TestFailTransport` (`errors.Is(err, tara.ErrTransport)`), `TestNewOpPanicsOnServiceMode`, `TestRequestsAreCopies`, and `var _ tara.Client = (*FakeClient)(nil)`.

**Accept:** `go test -race -count=1 ./tara/ ./tara/taratest/`

## EM-T3. Conformance suite

**Goal:** one function that checks a plugin against `docs/service-contract.md`.

**Files:** `tara/taratest/conformance.go`, `tara/taratest/conformance_test.go`.

**Do**
1. ```go
   // ToolCase gives the suite what it needs to run one tool successfully.
   // A tool with several branches (for example one per document kind) has
   // several cases with different names.
   type ToolCase struct {
   	Name      string            // unique among the cases; used in subtest names
   	Tool      string            // tool name
   	Args      string            // valid JSON arguments, "" for none
   	Responses map[string]string // endpoint name -> body of a 200 answer
   }

   // IdentityCase lets the suite exercise the service methods. Responses hold
   // 200 answers for the endpoints those methods use, for a session whose
   // principal and current subject is the person with id PrincipalID.
   type IdentityCase struct {
   	PrincipalID string
   	ChildID     string            // an id the principal may switch to; "" if none
   	Responses   map[string]string // endpoint name -> body of a 200 answer
   }

   // CheckProvider runs the conformance checks as subtests of t.
   // Every tool of p must have at least one ToolCase.
   func CheckProvider(t *testing.T, p service.Provider, cases []ToolCase, id IdentityCase)
   ```
2. Subtests, by name:

   | Subtest | Asserts |
   | --- | --- |
   | `declarations` | `tara.ValidateService(p, false)` passes; `Name()` matches `^[a-z][a-z0-9-]*$`; `Title()` is not empty |
   | `tools/names` | at least one tool; names are unique and match `^[a-z][a-z0-9_]*$`; every tool has at least one `ToolCase`, every `ToolCase` names a tool, case names are unique |
   | `tools/<name>/schema` | `InputSchema` is valid JSON, an object with `"type":"object"` and `"additionalProperties":false`; every property has a non-empty `"description"`; `OutputSchema`, when present, is valid JSON with `"type":"object"`; the tool's `Description` is 1–400 characters; `Handler` is not nil |
   | `cases/<case>/ok` | with the case's responses as 200 answers: no error; the result marshals to JSON of at most `tara.ResultLimit - 2048` bytes; `Refused()` is empty; at least one request was made; the result, decoded from JSON, is not deeply equal to any response body decoded from JSON |
   | `cases/<case>/unknown-argument` | the case's own arguments with one more property `"zz_unknown":1` merged in → an error `e` for which `errors.As(e, *tara.Error)` holds with `CodeBadRequest`; no request was made |
   | `cases/<case>/unauthorized` | every endpoint answers 401 → `errors.Is(err, tara.ErrMaybeExpired)` |
   | `cases/<case>/forbidden` | every endpoint answers 403 → `errors.Is(err, tara.ErrMaybeExpired)` |
   | `cases/<case>/server-error` | every endpoint answers 500 with body `CONFORMANCE-MARKER-7f3a` → `errors.As` to `*tara.Error` with `CodeUpstream`; its `Error()` does not contain `CONFORMANCE-MARKER` |
   | `cases/<case>/transport` | `FailTransport` on every endpoint → an error for which `errors.Is(err, tara.ErrTransport)` holds (the plugin returned the client's error unchanged) |
   | `cases/<case>/garbage` | every endpoint answers 200 with body `not json` → `*tara.Error` with `CodeUpstream`; no panic |
   | `cases/<case>/subject` | run as a subject with id `SUBJ-7c1e9a44` and a principal with id `PRIN-3b8f0d52`: no request contains `PRIN-3b8f0d52` in its path, query or headers |
   | `stateless` | run the `ok` step of every case twice in a row, first as subject `SUBJ-7c1e9a44`, then as `SUBJ-e5a20b17`: the second run's requests do not contain `SUBJ-7c1e9a44` |
   | `service/liveness` | with `id.Responses`: no error and an expiry in the future of `NewOp`'s `Now`. All endpoints 401 → `errors.Is(err, tara.ErrExpired)`. All 403 → `ErrMaybeExpired`. All 500 → `CodeUpstream` |
   | `service/refresh` | with `id.Responses`: no error; at least one request went to a `StateChanging` endpoint |
   | `service/complete-login` | with `id.Responses`: the principal's id is `id.PrincipalID` |
   | `service/current` (only for an `IdentityService`) | with `id.Responses`: the actor's id is `id.PrincipalID`. All 401 → `ErrMaybeExpired` |
   | `service/switch` (only for an `IdentityService` and a non-empty `ChildID`) | every endpoint answers 200 → `SwitchApplied`, nil. All 500 → `SwitchAmbiguous`. `FailTransport` → `SwitchAmbiguous`. All 401 → `errors.Is(err, tara.ErrMaybeExpired)`. Exactly one request, to a `StateChanging` endpoint, in each run |
   | `service/list-actors` (only for an `IdentityService`) | with `id.Responses`: the first actor is the principal |

   Tool handlers run with `NewOp(NewFakeClient(p, true), subject, principal)`; service methods run with `NewFakeClient(p, false)`. Each subtest recovers a panic of its own and reports it as a failure.
   A tool that returns `{"error":"resource_denied"}` for one of several calls (the partial-result rule of E4) still passes `unauthorized` only if the whole call returns `ErrMaybeExpired`: 401 and 403 are never partial.

   What the suite cannot check, and the reviewer of a plugin therefore checks by reading: that the plugin has no state; that it starts no goroutines and opens no files; that every identity-selecting parameter is built from `op.Subject`; that the kept fields are the right ones.
3. `conformance_test.go` defines two tiny providers in the test file: a correct one that must pass — one tool and two endpoints: an agent-readable GET for the tool, and a state-changing, not agent-readable GET that its `Refresh` uses (one endpoint cannot be both) — and broken ones — each violating exactly one row — run through `CheckProvider` with a recording `testing.T` substitute. Because `*testing.T` cannot be faked directly, structure the suite as an unexported `check(p service.Provider, cases []ToolCase, id IdentityCase) []Failure` (with `Failure{Subtest, Msg string}`) that `CheckProvider` calls and reports with `t.Errorf`; test `check` directly.

**Tests:** `TestGoodProviderPasses`, and one `TestDetects<Row>` per row of the table.

**Accept:** `go test -race -count=1 ./tara/taratest/`

**Do not** add checks that need a network or a real core.

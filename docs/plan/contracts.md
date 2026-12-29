# Contracts

Every name that more than one package uses is defined here. Tasks refer to this file by section number. If a task and this file disagree, this file wins and the disagreement goes to `QUESTIONS.md`.

What the declarations mean for a service plugin — who calls what, when, and what each side promises — is in `docs/service-contract.md`.

## 1. Module, packages, dependencies

Module `github.com/EmpiresHQ/tara-broker`, Go 1.27.5. Declarations below take effect at the introducing task. Preserve existing behavior until its cutover. No automatic registration, new dependency or change to a shared signature outside the specified rows.

| Directory | Package | May import, in non-test files (inside this module) |
| --- | --- | --- |
| `store/` | `store` | none |
| `authn/` | `authn` | none |
| `authn/authntest/` | `authntest` | `authn` |
| `providers/**` | provider | `authn` |
| `tara/` | `tara` | `store`, `authn`, `internal/loginqr` |
| `tara/taratest/` | `taratest` | `tara`, `service`, `authn`, `store`, `testutil/fakeportal`, `testutil/storetest` |
| `service/` | `service` | `tara`, `authn` |
| `services/**` | portal | `tara`, `service`, `authn`, reviewed `providers/{govsso,direct,dokobit}`, and exact `golang.org/x/net/html` for strict HTML parsing |
| `catalog/` | `catalog` | `service`, generated file alone imports portal leaves |
| `internal/portalgen/` | `main` | none |
| `internal/loginqr/` | `loginqr` | none |
| `internal/liveqr/` | `liveqr` | `tara`, `authn`, `store` |
| `update/` | `update` | `tara` (E15: finding, verifying and installing a release) |
| `router/` | `router` | `tara`, `service`, `store`, `authn`, `internal/loginqr`, `internal/liveqr` |
| `dashboard/` | `dashboard` | `tara`, `store`, `service`, `authn`, `internal/loginqr`, `internal/liveqr` |
| `daemon/` | `daemon` | `tara`, `service`, `store`, `router`, `dashboard`, `update`, `catalog`, `authn`, `internal/liveqr` |
| `cmd/tara-brokerd/` | `main` | `daemon`, `store`, `dashboard`, `tara`, `agents`, `update`, `authn`, `internal/loginqr` |
| `cmd/tara-cardsign/` | `main` | none (E17: the ID card helper, Linux and cgo only) |
| `testutil/writecheck/` | `writecheck` | `router`, `service`, `tara`, `store` (test harness only) |
| `testutil/fakeportal/` | `fakeportal` | none |
| `testutil/storetest/` | `storetest` | `store` (test helper only) |
| `skills/` | `skills` | none |
| `agents/` | `agents` | `skills` |

Until E18-T8 keep the three existing daemon imports. Test files may additionally use `testutil/writecheck`, `testutil/storetest`, `tara/taratest`, `testutil/fakeportal`, `authn/authntest`, `authn`, `store`, `service` and the MCP SDK. Core and edge integration tests may import existing fixture portals and `providers/govsso`. Portal tests never import sibling portals. Allow tara/taratest to use testutil/fakeportal. No production dependencies on test helpers. No MVP imports.

Review all in-process Go. Provider and portal production files may use pure data, encoding, URL, text, validation, context and time types. Portal production files may also import the exact package `golang.org/x/net/html` for strict HTML parsing; no subpackage, no other x/net package and no third-party import in provider source. For `net/http` allow Header, Status* and Method* selectors only. Reject dot/blank imports, disguised selectors, raw networking, filesystem, environment, unsafe, cgo, exec, logging, escape directives, goroutines, init, mutable caches and real-time waits, including build-tagged files. Allow existing immutable declaration tables and compiled regexes. Only the helper uses scard.

`scripts/check-imports.sh` enforces this table.

Third-party modules, exact versions:

| Module | Version | Used by |
| --- | --- | --- |
| `modernc.org/sqlite` | v1.64.0 | `store` |
| `github.com/modelcontextprotocol/go-sdk` | v1.9.1 | `router` |
| `github.com/skip2/go-qrcode` | v0.0.0-20200617195104-da1b6568686e | `internal/loginqr`, legacy `dashboard` and `cmd/tara-brokerd` during migration |
| `github.com/ebfe/scard` | v0.0.0-20241214075232-7af069cabc25 | `cmd/tara-cardsign` (E17) |
| `golang.org/x/term` | v0.49.0 | `cmd/tara-brokerd` (reading a password without echo) |
| `golang.org/x/net` | v0.57.0 | `dashboard` (E22-T2b public suffix validation), `services/maanteeamet` (exact `golang.org/x/net/html` parsing) |

## 2. Time

No non-test file calls `time.Now`, `time.Sleep`, `time.After`, `time.NewTimer` or `time.Tick`, except `tara/clock.go` and the test-helper packages `testutil/fakeportal` and `tara/taratest` (which may sleep for real time to synchronise tests). Everything else takes a `Clock`.

```go
// package tara
type Clock interface {
	Now() time.Time
	// After returns a channel that receives once d has passed. d <= 0 fires at once.
	After(d time.Duration) <-chan time.Time
}

// RealClock is the production clock. Now returns time.Now().Round(0): wall-clock
// time without the monotonic reading, so that differences show a suspend.
type RealClock struct{}
```

`testutil/fakeportal` provides `FakeClock`; it has the same two methods (it does not import `tara`; Go interfaces match structurally).

`context.WithTimeout` and `context.WithDeadline` use real time and are allowed. They are used for request and operation deadlines only. Anything a test must be able to trigger by advancing the fake clock — refresh, retry, login timeout, login polling, the unsettled window, the dashboard's idle timeout and throttle — waits on `Clock.After` or compares `Clock.Now()`.

Constants (package `tara`, file `tara/consts.go`):

```go
const (
	RefreshMargin   = 5 * time.Minute  // refresh this long before expiry
	RefreshReserve  = 60 * time.Second // operations must end this long before expiry
	MinOpBudget     = 10 * time.Second // do not start an operation with less time than this
	SwitchTimeout   = 15 * time.Second // one identity switch, detached from the caller
	RequestTimeout  = 30 * time.Second // one HTTP request to a portal
	RetryMin        = 5 * time.Second  // first retry delay for refresh and recovery
	RetryMax        = 60 * time.Second // retry delay doubles up to this
	TimeJump        = 2 * time.Minute  // a wait that overshoots by more than this is a time jump
	UnsettledWindow = 10 * time.Minute // how long a session stays flagged after an ambiguous switch
	QueueSize       = 16               // waiting agent operations per service
	LoginTimeout    = 5 * time.Minute  // one login attempt
	LoginPoll       = 1 * time.Second
	MaxLoginHops    = 20
	ResultLimit     = 64 * 1024        // bytes of JSON an agent may receive from one call
	ShutdownGrace   = 20 * time.Second
)
```

## 3. Errors

One error type crosses package boundaries. Its codes are the stable, machine-readable errors agents see.

```go
// package tara
type Code string

const (
	CodeNotConnected   Code = "not_connected"   // no live session; log in through the dashboard
	CodeDenied         Code = "denied"          // the token may not do this
	CodeActorRefused   Code = "actor_refused"   // the portal refuses to act as this identity
	CodeResourceDenied Code = "resource_denied" // the portal refuses this data for this identity
	CodeBlocked        Code = "blocked"         // the portal's firewall refused the request; retry later
	CodeBadRequest     Code = "bad_request"     // unknown service, tool or argument
	CodeQueueFull      Code = "queue_full"
	CodeTimeout        Code = "timeout"
	CodeUpstream       Code = "upstream_failure" // the portal failed or answered something unexpected
	CodeStorage        Code = "storage_failed"
	CodeDeliveryUnknown Code = "delivery_unknown"
)

type Error struct {
	Code Code
	Msg  string // safe for agents: never contains portal response text
}

func (e *Error) Error() string        // returns string(e.Code) + ": " + e.Msg
func Errf(code Code, format string, args ...any) *Error
func CodeOf(err error) Code           // errors.As to *Error; any other non-nil error is CodeUpstream; nil is ""
```

Rule: `Msg` is written by us. It never includes a response body, a cookie, a token or a personal code. Log lines follow the same rule: they contain codes, service names, endpoint names and task names only.

A response is a Cloudflare block when its status is 403, 429 or 503 and it either carries the header `cf-mitigated`, or its `Content-Type` is `text/html` and the first 64 KiB of the body contain `cf-error-details` (not `challenge-platform`, which Cloudflare also injects into a site's own pages); nothing else counts, so a portal's own 403 behind Cloudflare stays the portal's. A block never reaches a plugin as a response: for ordinary reads and service operations the core client returns `Errf(CodeBlocked, "the portal's firewall refused the request; retry later")`, which is neither `ErrExpired` nor `ErrMaybeExpired`, starts no session check and counts as no unsettled check. For an endpoint with `AgentWriteTool`, a block after dispatch is `CodeDeliveryUnknown` with no retry advice and still logs the same warning. In the login runtime a block on any hop fails the attempt with the owner-facing message "the portal's firewall refused the login; try again in a minute", after HF9-T2's single first-hop retry has applied. Every block logs one WARN line `portal firewall blocked a request service=<name> host=<host> path=<path as HF9-T2 logs it> status=<code> cf_ray=<cf-ray header or empty>`, never a body, cookie, query or token, and for ordinary reads and service operations the agent is told to wait a little and retry once; a named write gets no retry advice.

## 4. Identities

```go
// package tara
type Actor struct {
	ID       string // personal code or registry code
	Name     string
	Kind     string // "person" or "company"
	Relation string // the portal's own word: "SELF", "CHILD1", "MOTHER1", ...
}

type Switchable string

const (
	SwitchYes     Switchable = "yes"
	SwitchNo      Switchable = "no"
	SwitchUnknown Switchable = "unknown"
)

type KnownActor struct {
	Actor
	Switchable Switchable
}
```

The **principal** is the `Actor` who logged in. The **subject** is the `Actor` the portal session currently resolves to.

### Shared person registry (owner, 2026-12-16)

One registry per single-owner store. Every reviewed portal contributes verified identities through the common core. Match an Estonian person by the exact personal code, eleven ASCII digits including leading zeroes, after documented portal decoding. For eesti validate the EE prefix and strip it once as today. For health use the person code or its verified person-identifier OID extension. Never strip arbitrary prefixes, equate local patient IDs, infer identity from a name, or merge companies. A new portal using local IDs must supply an explicit authenticated mapping before cross-portal matching. Opaque keys remain local.

Keep every existing Actor.ID, principal, actor-cache and grant key unchanged. No value-wide redaction or actor-ID migration. One known_identities row per personal code, one identity_sources row per person, service and role. A person may be a principal on one portal and represented on another. First and last seen are minimum and maximum observation times in Unix seconds from the injected clock. Source names preserve the latest nonblank spelling, with a name_at timestamp independent of last_seen. For equal times pick the lexicographically smaller nonempty UTF-8 name. The display name is the newest nonblank source name, breaking ties by service then role ascending. Preserve a previously known name on an empty observation. Never print these values in diagnostics.

A typed person observation requires an authenticated principal or verified patient/actor path. Exclude arbitrary tool arguments, contact edits, token labels, error bodies, doctors and incidental people in clinical records. Capture only facts from successful portal responses. During login the portal’s CompleteLogin identifies the principal. Merge inside the guarded login transaction after all checks, including the pin. During discovery merge person rows inside ReplaceActors before copying prior switch metadata. Derive role from the pinned principal and subject, never a translated relation label. After a successful current-person or switch read-back record only the verified subject of the still-current generation. Reading a cached principal or redisplaying a page does not advance last_seen. A canceled, stale, rejected or ambiguous response cannot teach the registry anything.

```go
// tara, E19-T2c. Optional on a scoped Client. Do remains the only required method.
type SelfReporter interface {
    ReportSelf(actor Actor, phoneHint string) error
}
func ReportSelf(c Client, actor Actor, phoneHint string) error
```

Use ReportSelf when a parser already has verified self data that a time-only return would lose, or a phone suggestion at enrollment. The helper delegates to SelfReporter when supported. With older test clients lacking the optional interface it does nothing. Real and fake clients stage at most one consistent person per callback. Reject conflicting reports or use after close. The core supplies the trusted service and time, validates the report against the independently established principal, and consumes it only on successful callbacks under the generation guard. Treat a conflicting self report as identity failure before returning data or accepting recovery. No provider or portal gets the registry, another service’s jar, a general identity lookup or a writable store.

The owner dashboard may display names, codes and source portals. Group resolved grants by registry reference after local principal/actor lookup. Group dormant person selections by their saved registry reference and symbolic selections by owner and selector. Preserve per-service relation, switchability, patient scope and access. Use the full local triple when no trusted match exists. Matching a child never creates a grant, grants access to the owner, establishes an active patient or enables a ward workflow. Existing MCP tools continue to return authorized identity data as before. No cross-portal enrichment, unrestricted lookup, new MCP contact data, or name-based authorization.

## 5. HTTP to a portal

A service declares every endpoint it will ever call.

```go
// package tara
type Endpoint struct {
	Name          string   // unique within the service, e.g. "prescriptions"
	Method        string   // "GET", "PUT", "POST" or "DELETE"
	Path          string   // "/api/health-history/{id}": {name} is one path segment
	Query         []string // names of the query parameters that may be sent
	AgentReadable bool     // may be requested from inside a tool handler
	StateChanging bool
	AgentWriteTool string
	OnlyTool string
	ValidateBody func([]byte) error
	SendOrigin bool
	AcceptAny2xx bool // a named write accepts an empty or non-JSON 2xx body only when true
	MultipartJSONPart string // part name for a single application/json part; empty sends Body as is
	MaxBody int // zero means 64 KiB
}

type Request struct {
	Endpoint string            // Endpoint.Name
	PathArgs map[string]string // one value per {name} in Path
	Query    url.Values
	Header   http.Header       // extra headers (Accept, Content-Type, x-upp-personal-code)
	Body     []byte
}

type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

type Client interface {
	Do(ctx context.Context, req Request) (*Response, error)
}

// ValidateService checks a service's declarations.
func ValidateService(def Service, allowInsecureHTTP bool) error

// CheckRequest applies the request rules below and returns the endpoint and the
// path with its arguments filled in and escaped. agentMode is true for a
// client handed to a tool handler.
func CheckRequest(endpoints []Endpoint, agentMode bool, req Request) (ep Endpoint, path string, err error)
```

**Declaration rules** (`ValidateService`): the origin parses and has no path, query or fragment; its scheme is `https` (or `http` when `allowInsecureHTTP`, tests only); endpoint names are unique and non-empty; methods are `GET`, `PUT`, `POST` or `DELETE`; a `DELETE` endpoint is a named write: it requires `StateChanging` and `AgentWriteTool` and declares no body validator; a non-empty `MultipartJSONPart` is allowed only on a `POST` or `PUT` endpoint with `AgentWriteTool` and must be a valid header token; `AcceptAny2xx` is allowed only on an endpoint with `AgentWriteTool`; every path starts with `/`; every `{name}` is a whole segment and names are unique within a path; an endpoint is never both `AgentReadable` and `StateChanging`.

```go
// tara
type Authority struct { Agent bool; ToolName string; Write bool }
func CheckAuthorized(endpoints []Endpoint, a Authority, req Request) (Endpoint, string, error)
func CheckAuthorizedForPolicy(endpoints []Endpoint, a Authority, req Request, p Policy) (Endpoint, string, error)
// tara/taratest
func NewToolClient(def tara.Service, name string, write bool) *FakeClient
```

Preserve CheckRequest and NewFakeClient as unnamed compatibility calls. Derive Authority only from the actual selected tool after Authorize. AgentWriteTool requires StateChanging, forbids AgentReadable and names one declared write tool. OnlyTool narrows AgentReadable to one declared tool. The labelled E11 fine effect is the sole read-grant acknowledgement. Service-mode clients cannot call named mutations. No implicit access to refresh, switch or authentication endpoints. Shared POST paths require separate operation names and exact typed validators on every variant. Validate a frozen body before sending. A validator error maps to bad_request with a fixed message. An endpoint with `MultipartJSONPart` checks the raw body against `MaxBody`, `ValidateBody`, UTF-8 validity and JSON syntax before wrapping. The core then sends exactly one `multipart/form-data` part named `MultipartJSONPart`, of type `application/json`, containing the exact JSON body: no files and no other parts. The core generates the boundary and sets the request `Content-Type`; a plugin-supplied `Content-Type` on such an endpoint is `bad_request: header not allowed`. Endpoints without the declaration send `Body` unchanged as before. A multipart write after dispatch follows the same `delivery_unknown` rule and is never repeated.

Permit Accept, Content-Type (except on an endpoint declaring `MultipartJSONPart`, where the core owns it) and the verified health subject header only, plus the E12 exception X-Correlation-Id on the two Andmejalgija endpoints `data_systems` (`GET /andmejalgija/api/v1/data-systems`) and `usages` (`GET /andmejalgija/api/v1/usages`) only, and the constant header `X-Requested-With: XMLHttpRequest` on the Maanteeamet navigation endpoint `navigate` (`POST /pages/main.jsf`) only; every other endpoint rejects it and that endpoint rejects every other value. A portal may also declare the constant header `currentLanguage: et` in its Policy; only that exact declared name and value are allowed, and only on that portal. The landing secret header (`tabId` for the population register) and the declared CSRF header are never accepted from a plugin: the core adds them itself. Reject credentials, hop-by-hop fields, case aliases, duplicates, unsafe encodings, traversal and user-selected Origin. SendOrigin derives Origin from the exact declared portal. Cap request and response headers at 32 KiB each, 64 requests per operation and 8 MiB per decoded data response including errors. Strip Set-Cookie, token headers, the declared landing header and the declared CSRF header (matched without case) from responses after jar processing, and drop any other response header value containing the declared CSRF cookie value. Before a plugin sees a response, decode JSON first and compare decoded strings and keys, scrub echoed landing URLs by dropping the whole query, and fail closed with a fixed error on an unremovable raw, percent-encoded or escaped echo. Block warning logs never include a raw response header value: Cf-Ray is logged only when it matches its strict known form and holds no protected value, otherwise as the fixed word `present`. Test fakes reuse the same body and header scrubbing (`ScrubLandingResponseBytes`, `ScrubLandingResponseHeader`) so they match the real client. No redirect, implicit mutation retry or reuse beyond the operation; a named `DELETE` is bodyless and is never repeated.

**Request rules** (`CheckRequest`), checked in this order; each violation is `Errf(CodeBadRequest, <message>)` and nothing is sent:

| # | Rule | Message |
| --- | --- | --- |
| 1 | `req.Endpoint` names a declared endpoint | `undeclared endpoint` |
| 2 | authority permits the named read, write or service operation | `endpoint not available to tools` |
| 3 | `PathArgs` has exactly the keys named in `Path`; each value is non-empty and is not `.` or `..` | `path arguments do not match` |
| 4 | every key of `Query` is listed in `Endpoint.Query` | `query parameter not declared` |
| 5 | no key of `Query` has more than one value | `query parameter repeated` |
| 6 | a `DELETE` request has no body | `DELETE endpoint takes no body` |

The URL is `service.Origin()` + path, where each `{name}` is replaced by `url.PathEscape(value)`.

**What `Client.Do` returns.** Redirects are never followed: a 3xx is `Errf(CodeUpstream, "unexpected redirect")`. A network error is an error for which both `CodeOf(err) == CodeUpstream` and `errors.Is(err, ErrTransport)` hold. A body larger than 8 MiB is `Errf(CodeUpstream, "response too large")`. Any other HTTP status, including 4xx and 5xx, is **not** an error: the caller reads `Response.Status`.

For an endpoint with `AgentWriteTool`, once the request has left the process, a timeout, a broken connection, a 5xx status, a firewall block, a lost required cookie, an oversized or undecodable answer or an unremovable protected echo is `CodeDeliveryUnknown` with no response; the request is dispatched once and never retried. Session cleanup still runs when a response deletes a required cookie. A named write handler that already holds an accepted first receipt may turn a later `CodeDeliveryUnknown` into a partial receipt. A 4xx from a named write is still an answer the handler maps, and reads and service operations keep the status rule above. A `DELETE` request sends no body.

```go
var ErrTransport = errors.New("transport")
```

A client handed to a tool handler stops working when the handler returns: later calls return `Errf(CodeBadRequest, "operation is over")`.

## 6. What a service implements

```go
// package tara
type Service interface {
	Name() string   // "health"
	Title() string  // "Terviseportaal"
	Origin() string // "https://minu.terviseportaal.ee"
	Endpoints() []Endpoint

	// CompleteLogin proves the session after the selected binding finalizes.
	// It proves the session is authenticated and reports who logged in and
	// until when the session is valid.
	CompleteLogin(ctx context.Context, c Client) (principal Actor, expiresAt time.Time, err error)

	// Liveness reports the current expiry. It returns ErrExpired when the
	// portal's own session check says the session is dead.
	Liveness(ctx context.Context, c Client) (expiresAt time.Time, err error)
}

var ErrExpired = errors.New("session expired")

// ErrMaybeExpired is returned by a service when the portal answered 401 or 403
// to a request other than the liveness check. The core then asks Liveness
// whether the session is really dead; if not, the caller gets CodeResourceDenied.
var ErrMaybeExpired = errors.New("unauthorized")
```

A session check that gives no verdict (anything other than a live expiry or
`ErrExpired`) leaves the session connected, but the core counts such checks per
session: any settled check resets the count. On the third unsettled check in a
row within 10 minutes the core expires the session exactly as `ErrExpired`
does, with reason `unsettled`, logs one WARN line `session check could not be
settled three times; treating the session as expired service=<name>`, and the
operation that triggered it answers `not_connected`.

```go
// IdentityService is optional. A service that does not implement it can only
// act as the principal.
type IdentityService interface {
	// Current reads who the session resolves to right now.
	Current(ctx context.Context, c Client) (Actor, error)
	// Switch asks the portal to resolve the session to id.
	Switch(ctx context.Context, c Client, id string) (SwitchResult, error)
	// ListActors returns the identities the principal may act as, including
	// the principal itself. The core calls it only while the subject is the principal.
	ListActors(ctx context.Context, c Client) ([]Actor, error)
}

type SwitchResult int

const (
	SwitchApplied   SwitchResult = iota // 2xx
	SwitchDenied                        // the portal refuses this identity (health: 404)
	SwitchProtocol                      // we built the request wrong (400, 406, 415); nothing changed
	SwitchAmbiguous                     // anything else: the outcome is unknown
)
```

`Switch` returns a non-nil error only together with `SwitchAmbiguous`. For a 401 or 403 that error is `ErrMaybeExpired`.

The service client is confined to the declared service operations and reads. It cannot issue named tool mutations.

### Registration and policy (E18, E20)

```go
// service/manifest.go
type Plugin interface {
    Provider                         // tara.Service and Tools() []Tool
    Manifest() Manifest
}
type Manifest struct {
    Category string                  // "state", "health/providers", "health/labs"
    Icon     string                  // embedded glyph key
    Order    int                     // 0 sorts after explicit order
    Policy   tara.Policy
}
func Compile(providers []Provider) (map[string]tara.Policy, error)

// tara/policy.go
type Policy struct {
    Platforms PlatformClaims // E19-T10b, zero when this portal has no claims
    Login   LoginPlan
    Session SessionPolicy
    Cookies []CookieRule
    Landing LandingRule
    ConstantHeaders []ConstantHeader
    CSRF CSRFPolicy
}
type CSRFPolicy struct {
    Cookie, Header string // exact cookie name and the header filled on named writes; both empty means none
}
type CookieRule struct {
    Name, Path string                // exact name, permitted cookie path
    Domain string                    // empty means the portal host only
    Required bool
}
type LandingRule struct {
    Path, Query, Header string       // "/auth", "TabId", "tabId"
}
type ConstantHeader struct {
    Name, Value string               // only "currentLanguage" + "et"
}
type LoginPlan struct {
    Bindings []authn.Binding         // ordered, one or more, selected per attempt
}

// tara
type Maintenance uint8
const ( Renew Maintenance = iota + 1; Probe; Passive )
type SessionPolicy struct { Mode Maintenance; Margin, Every, Estimate, MaxAge time.Duration }
type Refresher interface { Refresh(context.Context, Client) (time.Time, error) }
type SelfVerifier interface { VerifySelf(context.Context, Client) (Actor, error) }
// each portal
func Plugin() service.Plugin
// catalog
func builtins() []service.Plugin
func Providers() []service.Provider
```

Compile validates each Plugin, unique service and tool names, closed schemas, category path, local icon key, nonnegative order, real origin, policy, offers and referenced endpoints. Preserve concrete values. Freeze slices and maps. Generated constructors sort by import path. Display positive order then name, zero last. The production factory always supplies manifests. Preserve injected test providers without manifests only as explicit test fixtures. A non-nil Options.Policies exactly covers Services. Only bare test fixtures may omit policies, with login disabled and legacy maintenance defaults. Keep existing concrete LoginStart and LoginHosts for GovSSO bindings. Remove them from required Service in E19-T4. Move Refresh into Refresher in E20-T2a. A self-only portal with SelfVerifier must prove a nonempty matching principal before publication, on recovery and before every operation. Never combine with IdentityService.

Renew requires Refresher and positive Margin, or Estimate with zero Margin when the portal reports no expiry. Schedule at max(now+RetryMin, expiry−Margin), bounded by the effective limit. A Renew-by-estimate session counts Estimate from login or the last successful renewal: login and a successful renewal reset that baseline, an account or liveness probe keeps it, and a restart renews at once; a successful renewal whose estimated deadline equals the previous one on a frozen clock is progress, not a failure. Probe uses positive Every with Liveness only. Passive has no maintenance. Never advance success time on no progress. Clamp to earliest reported time (or positive Estimate for zero), binding and portal caps measured from the original auth anchor. Preserve deadlines and back off on failure. Expiry has priority. No estimate exhaustion or transient error authorizes automatic card use. Health and eesti use Renew with 5 min margin and GovSSO 12 h cap. SMIT fines probes every 9 min with a 14 min estimate. Native portals need separate evidence. Require exact issuer and cookie scope throughout receipt, promotion, rotation and restart. Limit jars to 64 cookies of 4096 bytes each. Preserve mandatory paths, Secure and prefix rules.

A portal may declare one CSRF pair (`CSRF`): an exact cookie name and the header the core fills from that cookie on an endpoint with `AgentWriteTool` only. Both fields are set or both are empty. The cookie name must be a valid cookie token, the header name must be a valid non-reserved header name that does not collide with the landing header or a constant header, and if `Cookies` names the cookie it must be exactly one rule and not `Required`. With no rule naming it the core accepts it as an optional host-only cookie at `/` from the portal origin (upgrading it to Secure like `UpgradeSecure`). The cookie stays optional for login, reads and renewal: a session without it keeps logging in, reading and renewing, and only a named write is refused before anything is sent with the fixed error `not_connected: log in again through the dashboard` (`CSRFMissingMessage`), leaving the session connected. On a write the core copies the cookie's value from the same cookie snapshot used to build the outgoing `Cookie` header into `CSRF.Header` and sends it only to the exact bound portal origin; a changed origin or redirect target never receives it, and the write is refused if the target is not that origin. It is never sent on reads, service operations or renewals (including state-changing GET renewals). A plugin cannot set or override the header; a request carrying it is `bad_request: header not allowed`. The value never reaches the plugin, logs, audit rows, status, views or errors during login attempts or session use; the declared header name is stripped from response headers in any casing, any other response header value containing the cookie value is dropped, and an echo in a login or session response body, redirect or block log fails closed or is scrubbed under the protected-value rules. The login attempt reserves the declared CSRF header from provider-supplied headers without ever adding it to login requests. Portals declaring no CSRF pair behave as before.

A portal may declare the one supported landing rule (`Landing`): path `/auth`, query `TabId` and header `tabId`. The landing is the first successful (2xx) final response on the exact portal origin with exactly that path; it binds the value once from that request URL. Missing, repeated, empty, malformed or invalid values there fail the login with the fixed message `the portal did not return the required login landing value` before Finalize and CompleteLogin. Earlier pages and redirect targets never bind: their values only join the per-attempt filtering set, and later answers never change or clear the bound value. Values are 1–256 URL-safe unreserved ASCII bytes (`A-Z a-z 0-9 . _ ~ -`). The core reads the portal origin once per attempt and uses that value for capture, cookie promotion, the secret and the session; it stores the value and canonical origin together in the session row, survives restart, cookie rotation and database upgrade, goes away with the session, and is never shown to a plugin, a log, an audit row or an error. A changed origin or port at completion or recovery means a new login, and the secret is not sent. The core sends it itself only to that bound portal origin, never to an issuer or another origin, including across redirects; foreign redirect targets drop the declared query and are refused if any protected value remains. A callback URL or log query is dropped as a whole, not one parameter. Response headers matched to the declared landing header in any casing, callback reply URLs and Locations, and echoed URLs or secrets in headers, bodies and JSON are filtered with every value seen in the attempt, including the one sent on that request; JSON is decoded before comparison so escaped strings and keys cannot pass, and an unremovable raw, percent-encoded or escaped echo fails closed with a fixed error. A plugin cannot set or override the secret header, and caller-supplied declared headers are removed before any header is set. A portal may also declare the one supported constant header `ConstantHeaders: [{Name: "currentLanguage", Value: "et"}]`; the core sends it on the declaring portal's origin only, and the request allowlist accepts it with that exact declared name and value from a plugin as well. A different origin or port receives neither declared header even when a plugin supplied the constant header itself. Portals declaring neither see no change.

### Patient platforms and care evidence (E19-T10)

```go
// tara
type PlatformClaims struct { Hosts, Codes, PracticeRegCodes []string }
type PlatformIndex struct { /* immutable host and practice maps */ }
func NewPlatformIndex(claims map[string]PlatformClaims) (*PlatformIndex, error)
func (x *PlatformIndex) Match(host, practiceReg string) (service, matchedBy string)
func PlatformHost(raw string) (host string, ok bool)

type CareData struct {
    GPCode, GPName, GPList string
    PracticeReg, PracticeName string
    PlatformCode, PlatformName, PlatformHost string
}
type CareSource interface {
    ReadCare(ctx context.Context, op *Op) (CareData, error)
}
type PracticeEvidence struct {
    PracticeReg, GPCode string
    LocalPractice, LocalGP string
    Membership string // "", "member" or "former"
}
type CareReporter interface {
    ReportCare(CareData) error
    ReportPractitionerRefusal() error // T10l
}
type PracticeReporter interface { ReportPractice(PracticeEvidence) error }
func ReportCare(c Client, data CareData) error
func ReportPractitionerRefusal(c Client) error // T10l
func ReportPractice(c Client, evidence PracticeEvidence) error
```

E19-T10b adds Platforms to tara.Policy, nested under service.Manifest.Policy. The shared index takes copied claims keyed by plugin ID. service.Compile validates it over the whole built-in set including disabled entries. The router and core each derive the same immutable index from their validated inputs. Exactly one trusted CareSource is allowed if present. Neither layer imports concrete plugins. Reject duplicate host aliases, practice registrations or optional measured platform codes within and across plugins. Validate each namespace separately. PracticeRegCodes must be verified, unambiguous eight-ASCII-digit organizationRegCode strings with leading zeroes preserved. Empty slices mean no claims. Reject empty entries. Claims are routing metadata only. They never authorize transport or change cookie scope.

Extract a lower-case ASCII DNS hostname from a bare DNS host or an absolute HTTPS URL with host, no credentials and no non-default port. Validate DNS labels and lengths, reject IP literals, controls, backslashes, escaped authority, wildcards, trailing dots, empty labels and relative URLs. Discard paths, queries and fragments. Never store, fetch or log the full URL. Declarations contain bare normalized hosts only. Preserve an unrecognized valid host. For a malformed URL retain no host. Match returns the plugin ID and "host" for an exact declared host, including when a practice claim would disagree. Only when no host matches try the exact organizationRegCode in PracticeRegCodes and return the plugin ID and "organization_reg_code". Otherwise return "" and "none". Platform codes are optional metadata only. Never route by suffix, inferred www alias, names, branch, clinicId, register.id or public clinic directory. A name match is advisory for SENIOR review only. No runtime directory lookup. Synthetic data cannot establish production claims.

CareData and PracticeEvidence contain no actor or source selector. The reporting helpers delegate to optional scoped reporters, with no side effect on older stand-alone test clients. Real and fake clients enforce scope. Only the authenticated source’s verified subject can report care. Only the matched target’s verified same person may report practice evidence. HF1-T1 precedes E19. The reference is the practitioner part of Health overview for both self and represented actors. Take the same practitioner result during profile and overview without another request. On connection and daily use only the existing practitioner GET with the verified subject header. Decode result with one parser for all four paths. Use HF1 fields organizationName, organizationRegCode, practitionerName, practitionerCode, practitionerListName, platform.name, optional platform.code and platform.url. Normalize the URL to a host before storage. Require a nonempty stable GP code and an eight-digit practice registry string. Keep GP name and list, practice name and platform code/name/host when present. Never ingest contacts, insurance, bearer data or a URL. An incomplete or malformed observation cannot end a relation or advance its check time. Preserve the HF1 projections. Record a valid practitioner observation even if a sibling part is refused. A failed whole tool or sibling part cannot establish practitioner refusal.

The service worker performs a change-detection pass on each successful transition to connected, including recovery, after actor discovery. Use one practitioner read per eligible distinct person in that pass. Include the principal and current actor rows under that principal, exclude refused or unsupported roles and verify any unknown switchability via the ordinary guarded switch and read-back. If discovery fails, try only the proven principal. Repeat one background pass every 24 h of connection, one practitioner request per actor per daily pass. Profile/overview evidence and a new connection are independent of this allowance. Never replay skipped days. Use the existing Clock, next and waitUntil. Track due time and remaining actors per session generation, yield between actors and honor expiry, recovery, switch budgets, persistence, shutdown and foreground work. After a clock jump coalesce recovery and due work. No pass on a routine extension or explicit rediscovery alone.

Use the current published session in the worker directly, never recursive Run or a second HTTP worker. A stale generation, unsettled session, failed subject proof, insufficient budget or disconnect prevents the read. Keep authoritative expiry handling and cookie persistence. Never request extension to fit this job, advance renewal success from care, trigger login, extend any cap, retry a failed actor continuously or let a missed day affect the validity of the GP. Issue one fixed admin audit per background lookup with source, opaque subject and outcome. No patient or care detail in diagnostic or activity fields.

### Authentication (E18–E22)

```go
// authn/authn.go
type Method string                  // smartid-qr, smartid-code, mobile-id, id-card
type InputKind string               // none, personal-code, phone-and-code, widget
type Surface string                 // qr-link, qr-png, compare, widget, redirect, none
type Offer struct {
    Binding string                  // stable portal-local key
    Provider string                 // stable implementation ID
    Method Method
    Input InputKind
    Surface Surface
    StoredPush bool                 // permits one direct, bound push with saved inputs
    LocalCard bool                  // permitted to request a daemon proof
    Choices []Method                // only for a provider-managed chooser
}
type Selection struct { Binding string; Method Method }
type Provider interface {
    ID() string
    Offers() []Offer
    Run(context.Context, Runtime, Offer, Start) (Proof, error)
}
type Binding struct {
    Key string
    Provider Provider
    Allowed []Method                // portal subset, cannot add capabilities
    Routes []Route                  // portal-only pre-auth operations
    ProviderRoutes []OriginRule     // approved provider requests and redirects
    Prepare func(context.Context, PortalIO, Offer) (Start, error)
    Finalize func(context.Context, PortalIO, Proof) error
    MaxAge time.Duration            // additional upper bound for this route
}
type Start struct { Redirect, SessionToken, State string }
type Proof struct {
    Kind ProofKind                  // Landed, SessionInJar, ReturnToken, RedirectResult
    ReturnToken, State string
}
type Route struct { Key, Method, Path string; HTML bool } // HTML: provider GET route, or an approved POST route on https://tara.ria.ee (qr-init, mid-init, accept), whose reply is an HTML page within the 1 MiB limit
type OriginRule struct {
    Origin string
    Routes []Route
    AllowRedirectGET bool           // exact origin, bounded chain, GET only
}
type PortalIO interface {
    JSON(context.Context, string, any, any) error // key, typed input and output
}
type Runtime interface {
    PortalIO
    Now() time.Time
    Wait(context.Context, time.Duration) error
    Inputs(context.Context) (Input, error)
    Show(Prompt) error
    Browser(context.Context, BrowserLaunch) (BrowserResult, error)
    Request(context.Context, Request) (Reply, error)
    CardProof(context.Context, string) (WebEIDToken, error) // nonce only
}

type ProofKind uint8
const ( Landed ProofKind = iota + 1; SessionInJar; ReturnToken; RedirectResult )
type Input struct { IDCode, Phone string }
type Prompt struct {
    Surface Surface
    DeviceLink, PNGDataURI, ControlCode string
    FrameUntil time.Time
    Verifying bool
}
type Request struct {
    Route, URL string
    PathArgs map[string]string // senior, 2026-12-20, E22-T4c: one value per {name} segment of the keyed Route.Path
    Query url.Values           // E22-T4c: query of a keyed request, encoded by the runtime
    Header map[string]string
    Body []byte
    Follow bool
}
type Reply struct { Status int; URL, Location string; Body []byte }
type BrowserLaunch struct { Origin, Path, SessionToken, State, Challenge string; Method Method; Until time.Time }
type BrowserResult struct { Challenge, ReturnToken, State string }
type WebEIDToken struct { UnverifiedCertificate, Algorithm, Signature, Format, AppVersion string }
func ValidateBinding(b Binding, portalOrigin string) error
func ValidateProof(p Proof) error

// providers/govsso
type Config struct { Start func() string; ExtraHosts []string; ViaGovSSO bool }
func Bind(c Config) authn.Binding

// providers/direct
type Config struct {
    Endpoints []authn.Route         // private to login, relative to Origin
    QR func() Exchange
    Classic func() Exchange         // ID code only, if actually supported
    Mobile func() Exchange
    Card *CardFlow // add this field and its type together in E21-T8a
}
type Phase uint8
const ( Init Phase = iota; RefreshFrame; PollStatus )
type Exchange struct {
    Init, Refresh, Status string    // declared endpoint names, Refresh optional
    Body func(Phase, authn.Input) (any, error)
    Parse func(Phase, []byte) (Step, error)
}
type Step struct {
    Result StepResult              // Pending, Authenticated or Rejected
    DeviceLink, PNGDataURI, ControlCode string
    RefreshEvery, PollEvery time.Duration
    Failure LoginFailure           // enumerated reason, no portal text
}

type StepResult uint8
const ( Pending StepResult = iota + 1; Authenticated; Rejected )
type LoginFailure string // "refused", "expired", "invalid"
func Bind(key string, cfg Config) authn.Binding
func FixedJSON(body any) func(Phase, authn.Input) (any, error)
type CardFlow struct {
    Challenge, Submit string
    ChallengeBody func() any
    Nonce func([]byte) (string, error)
    SubmitBody func(authn.WebEIDToken) (any, error)
    Completed func([]byte) error
}

// providers/dokobit
type Portal struct {
    Mint, Finish, ReturnField, Locale, FrameOrigin, FramePath string
    Methods []authn.Method
    Check func(context.Context, authn.PortalIO) error
}
func Embedded(key string, cfg Portal) authn.Binding
func Headless(key string, cfg Portal) authn.Binding // senior, 2026-12-20, E22-T4c: binding key dokobit-headless, classic Smart-ID (personal-code, compare, StoredPush) over plain HTTP, no widget
```

Use provider IDs govsso, direct and dokobit. Stable binding keys govsso, smit, native, dokobit-embedded and dokobit-headless. Offers intersect provider, binding, configuration, source and verified evidence. No implicit capability. A chooser is widget-only and lists its real methods. Smart-ID QR accepts none with qr-link or qr-png. Classic uses personal-code and compare. Mobile-ID uses phone-and-code and compare. A widget or redirect may own input and comparison for a verified method. Local card requires none, none, LocalCard and explicit opt-in. StoredPush is true only for verified one-shot classic/Mobile-ID with broker-managed inputs. No TARA classic. Browser-only manual entry never advertises stored push. A widget card has no access to the helper.

Prepare, Run, Finalize and completePortal run once in order on one attempt jar. PortalIO.JSON accepts declared same-origin keys, nil input for no body and typed output; nil output is status-only (senior, 2026-12-20, E22-T4a): send, require 2xx, read and discard the body within the small JSON limit, decode nothing. Provider Request is restricted by key, method, path and exact HTTPS origin including port. URL is for an approved start, query or redirect only. Limit redirects to 20 GET hops. Reject userinfo, reposts and wrong landing. Upgrade the existing measured fines HTTP landing before transport. Only the test override permits loopback HTTP. Keep the 30 s per-request and five-minute attempt deadlines. Limit decoded HTML to 1 MiB on a declared provider HTML GET route or the approved POST routes on https://tara.ria.ee (qr-init, mid-init and accept), small authentication JSON to 64 KiB, frame JSON to 256 KiB and PNG to 128 KiB and 1024×1024 pixels. Reject other image types. Retire prompts on stage change or FrameUntil.

Landed requires verified actual portal landing. SessionInJar carries no payload. ReturnToken requires a single opaque token. RedirectResult also requires verified state. No proof is a published session. Confirm portal identity and time before guarded save. Keep challenge, token, QR and input material exclusively in the selected attempt except the protected owner record. No authentication inputs in status, grants, audit, logs, socket, MCP or URLs. A code independently returned as portal identity retains its authorized use under §4. A plugin only receives inputs required by the selected protocol. Browser launches use a separately approved integration site. The daemon never executes the SDK or calls a guessed endpoint.

```go
// internal/loginqr
func ValidatePNG(dataURI string) (base64PNG string, err error)
func Image(deviceLink, base64PNG string) (dataURI string, err error)
func Terminal(deviceLink, base64PNG string) (string, error)
// authn/authntest
type Runtime struct {
    At time.Time
    Input authn.Input
    Requests []authn.Request
    Prompts []authn.Prompt
    OnRequest func(authn.Request) (authn.Reply, error)
    OnJSON func(string, any, any) error
    OnBrowser func(authn.BrowserLaunch) (authn.BrowserResult, error)
    OnCard func(string) (authn.WebEIDToken, error)
}
type Case struct { Name string; Offer authn.Offer; Start authn.Start; Run func(*testing.T, authn.Provider) }
func CheckProvider(t *testing.T, p authn.Provider, cases []Case)
// testutil/fakeportal
func Transport(routes map[string]http.Handler) http.RoundTripper
// tara/taratest
type PortalCase struct {
    Plugin service.Plugin
    Options tara.Options
    Login func(*testing.T, tara.Broker, authn.Offer)
    Call func(*testing.T, tara.Broker)
    Advance func(*testing.T, time.Duration)
    Check func(*testing.T, string, tara.Broker)
}
func CheckPortal(t *testing.T, makeCase func(*testing.T) PortalCase)
```

Implement authn.Runtime on *authntest.Runtime with a canceled-context check on every method. Advance At on Wait and fail on an unscripted operation. Implement ValidateBinding and ValidateProof in authn. Binding.Prepare and Finalize may use only PortalIO.JSON. JSON key maps to the route with exact path and method. Empty-body operations pass nil. Send JSON Accept, JSON Content-Type and broker-derived Origin for direct and Certific requests. Use json.RawMessage for provider codecs requiring byte-level validation.

PortalCase.Options uses a temporary store, fake clock and exact-origin transport. The kit owns core start, close and recreation over saved state. Check labels are login, call, recovery, expiry and disable. Test helpers use scripted synthetic responses only. E20 extends taratest.ToolCase with `Script func(*FakeClient)` for ordered answers and `SubjectID string` for self-only fixtures. Zero values preserve existing cases. A provider with a self-only fixture uses that subject as both principal and subject. Test mixed roles separately. The existing 401, malformed, transport and 500 cases apply before dispatch. For ambiguous failures after dispatch require delivery_unknown and no replay.

## 7. Tools

```go
// package service
type Tool struct {
	Name         string          // "prescriptions"
	Description  string          // one or two sentences for the agent
	InputSchema  json.RawMessage // JSON Schema, type "object", "additionalProperties": false
	OutputSchema json.RawMessage // JSON Schema of the result; may be nil
	Handler      Handler
	StoredRead string // empty, or "care_team" only for the registered CareSource
	Write bool
	Effect string // empty except "acknowledges receipt" on fines.fine
	Actions []string // optional fixed audit action words this tool may record
	Confirmed bool   // previewed write: Handler returns Preview or Choices; Dispatch changes the portal
	Dispatch  Handler // required when Confirmed, nil otherwise
}

type Handler func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error)

// A confirmed tool's Handler never changes the portal. It returns either a
// public preview with opaque private relevant state bytes, or public choices.
// State is copied verbatim and compared exactly in broker memory only, never
// JSON-encoded or serialized; the plugin must include every relevant field.
type Preview struct {
	Preview any    `json:"preview"` // public, shown to the agent
	State   []byte `json:"-"`       // opaque private relevant state, broker memory only
}
type Choices struct {
	Choices any `json:"choices"` // public choices, no id, no state, cannot dispatch
}

type Provider interface {
	tara.Service
	Tools() []Tool
}

// DecodeArgs decodes args into v and rejects unknown fields.
// Empty or null args decode as an empty object.
func DecodeArgs(args json.RawMessage, v any) error // returns *tara.Error with CodeBadRequest

// CopyEndpoints returns a deep copy of a service's endpoint declarations,
// including the query-argument lists.
func CopyEndpoints(endpoints []tara.Endpoint) []tara.Endpoint
// CheckOp refuses an operation without a client (CodeBadRequest "no operation")
// or without a verified subject (CodeBadRequest "operation has no subject").
func CheckOp(op *tara.Op) error
// CheckSize refuses v when its JSON encoding exceeds ResultLimit-2048;
// a marshal failure or an oversized value is CodeUpstream.
func CheckSize(v any) error
// DecodeOne decodes exactly one JSON value into v, keeping numbers exact.
// Malformed or trailing data is CodeUpstream "unreadable answer".
func DecodeOne(body []byte, v any) error
// NoArguments is the closed input schema of a tool that takes no arguments.
const NoArguments = `{
	"type": "object",
	"properties": {},
	"additionalProperties": false
}`
```

```go
// package tara
type Op struct {
	Client     Client // agent mode
	Subject    Actor  // verified: the portal resolves the session to this identity
	Principal  Actor
	Now        time.Time
	Contact    OwnerContact // the stored booking phone and e-mail when the operation started; each empty when unset or unreadable
	SessionGen uint64       // active session generation of this operation
	Action     string       // optional fixed audit action word chosen by the tool
}
type OwnerContact struct{ Phone, Email string }
func (op *Op) Refusal(ctx context.Context, err error) error // classify a mid-handler refusal; the session check runs at most once per operation
```

A handler returns a value that `encoding/json` can marshal. It never returns a portal body as a string.

A tool that returns a list uses this envelope and accepts an optional integer argument `offset` (default 0):

```json
{"items": [...], "total": 37, "offset": 0, "complete": false, "next_offset": 12}
```

`total` is the number of items the portal returned; `items` starts at `offset` and holds as many whole items as fit under the size limit; `complete` is true when `offset + len(items) == total`; `next_offset` is present only when `complete` is false.

For new remote pagers use limit 1–25 (default 10) and nonnegative offset, or page and size for e-contacts. Total may be absent only when unknown. Supply complete and a usable next_offset or next_page for partial results. A bounded scan unable to establish a safe window must report a fixed limit error, never fabricate a total. Preserve order and whole records with 2048 bytes of headroom under ResultLimit. DecodeArgs rejects duplicate, unknown, null and wrong-case members. Clinical IDs are explicit nonempty strings. Message text is nonblank UTF-8 up to 8192 bytes.

```go
// service, E20-T6b
type Delivery struct {
    Status string `json:"status"` // "sent" or "partial"
    MessageID string `json:"message_id,omitempty"`
    ConversationID string `json:"conversation_id,omitempty"`
    ActionID string `json:"action_id,omitempty"`
    Operation string `json:"operation,omitempty"`
    Completion string `json:"completion,omitempty"` // "completed", "rejected", "unknown"
}
```

A booking returns `service.Booking` instead (E24-T5): status `booked`, the appointment id, time, practitioner, place, the clinic's `terms`, `payment`, and `incomplete` when details could not be read after the confirmation. A booking takes two named writes, a hold that lapses by itself and one confirmation. A failed hold is `upstream_failure`: nothing was booked. A failed or unreadable confirmation is `delivery_unknown` with `tara.BookingUnknownMessage`. The conformance case names the hold in `ToolCase.Hold`.

A confirmed write returns a Delivery value. Partial means an accepted first send with a failed or uncertain second step. Preserve the receipt and audit partial. A known refusal yields a safe fixed error. A lost or ambiguous first result yields CodeDeliveryUnknown with “delivery unknown, check the conversation before sending again”. New portal write tools use `tara.PortalUnknownMessage` (“delivery unknown, check on the portal before sending again”), registered as a safe message; clinical conversation tools keep the conversation advice. No portal, transport, core, agent guidance or test may prescribe automatic resend. Finish audits the outcome before releasing results. Requests never include actor overrides, attachments or user-controlled routes. No message subject, text, receipt or response payload enters audit. CheckProvider exercises each write with a named fake client, denied sibling, exact route and secret markers.

```go
// service, shared result of a new portal write
type WriteResult struct {
    Status string `json:"status"` // "sent" or "accepted"
    State  any    `json:"state,omitempty"` // optional plain observed state
}
```

New portal writes may return `service.WriteResult` instead of `service.Delivery`. Its status is `"sent"` when the write was accepted, with the optional plain `State` observed afterwards. When the write was accepted but the read of the state afterwards failed, its status is `"accepted"` ("accepted, but the state could not be read again") and `State` is omitted; an accepted write is never turned into a failure or `delivery_unknown` by that later read. Existing clinical `Delivery` and booking `Booking` results are unchanged.

A 2xx with a non-JSON or empty body is accepted only for endpoints that declare `AcceptAny2xx`. Undeclared endpoints keep requiring the response handling of their existing tools (clinical, booking and others are unchanged): a non-JSON 200 is `delivery_unknown`, and an empty 204 is `delivery_unknown` unless it is one of the two narrow existing rules. The health `cancel_appointment` endpoint `dr-cancel` has the measured empty-204 rule and must still re-read the appointments list; perearst24 keeps its recorded conservative rule that an empty or JSON body is accepted. Both still reject a non-JSON 200. A lost response or 5xx after a named write is still `delivery_unknown` with exactly one dispatch.

An accepted `WriteResult` must omit `State`: status `"accepted"` with any non-nil state is invalid. A successful write followed by a state read returns status `"sent"` with the observed plain state, or status `"accepted"` with no state and no error when that read fails; the write is dispatched once in both cases.

CheckProvider covers accept-any-2xx writes: for a named write whose dispatched endpoint declares `AcceptAny2xx`, an empty 204 and a non-JSON 200 are accepted with exactly one dispatch; a lost response and a 5xx are `delivery_unknown` with exactly one dispatch; every ordinary write exercises the empty-204 row and an undeclared endpoint without an existing rule must reject it, and an undeclared endpoint still rejects a non-JSON 200. For a confirmed tool the suite runs a fresh preview phase with read-only authority and asserts zero writes, then on one fresh operation client runs the confirmation read, compares its private state byte for byte with the preview state (a mismatch fails without dispatch), and grants that same client single-write authority for the dispatch so scripted history is preserved. Its rows cover a successful dispatch, sibling write-grant denial, empty 204, non-JSON 200, a lost response and a 5xx, asserting exactly one named write and no refused attempt outside the intentional sibling denial. Successful dispatch results get the same JSON, size, projection and refusal checks as normal ok results. Diagnostics never repeat a plugin's arbitrary status value. All existing conformance rows stay.

### Confirmed writes (task 044)

A write tool with `Write:true` may set `Confirmed:true` and a `Dispatch` handler; a confirmed tool must write and a non-confirmed tool has no Dispatch. Its `Handler` reads the current state with read-only authority and returns `service.Preview{Preview,State}` or `service.Choices{Choices}`; it never mutates. Choices are a distinct public result with no confirmation id, no private state and no authorization: they cannot dispatch and nothing can confirm them. Naming the target again yields the normal preview.

A call without a confirmation id returns the public preview plus a one-time `confirmation_id`; it changes nothing on the portal. The id is held in broker memory only, valid for 10 minutes on the injected clock, and bound to the token, service and tool, canonical arguments without the two confirmation fields, actor selection (`as`), active session generation, principal and the private relevant state. State is opaque `[]byte` copied verbatim by the broker (never JSON-encoded, so fields cannot be silently dropped); the plugin chooses exactly what bytes represent all relevant state and excludes volatile values. If the whole preview answer (subject, preview, id) exceeds `tara.ResultLimit`, the broker returns the fixed `result too large` error, stores no usable confirmation and sends nothing; the preview is never shortened.

Sending needs both `confirm:true` and a valid `confirmation_id` with matching normalized arguments. A confirming call runs the read handler again with read-only authority and compares its fresh private state; any binding difference refuses and sends nothing. The broker validates and consumes the id atomically before dispatch, using the active operation's session generation; a replay, another token or session, changed arguments or changed state is refused. The id is consumed before dispatch even when the result is unknown, and a daemon restart drops all ids. The dispatch handler then gets write authority for exactly one named mutation; a second named write in the same operation is refused. Existing write tools with `Confirmed:false` keep their previous behavior. The id never appears in logs, audit or error texts; private State is never serialized to MCP, logs, audit or errors.

```go
// testutil/writecheck, E20-T9b
type Case struct {
    Plugin service.Plugin
    Broker tara.Broker
    Store *store.Store
    Clock tara.Clock
    PrincipalID, Tool, OtherTool, Args, Outcome, Marker string
    Mutations func() int
    WantMutations int
}
func Check(t *testing.T, c Case)
```

Run against a connected temporary self-only instance. Args holds a JSON object with synthetic markers. Count remote mutation attempts only. Denied cases must leave this count unchanged. The authorized case checks the returned receipt or fixed error, delta in mutation count and audit outcome. Do not print Args, real identifiers or marker contents. The portal fake itself verifies exact request shapes.

E19-T10i defines one stored read descriptor and T10j registers it. For the sole CareSource only, name and StoredRead must both equal `care_team`, Write must be false, Effect empty and Handler a pure query decoder. Use this query type.

```go
// service
type CareQuery struct {
    Before int64 `json:"before"`
    Limit int `json:"limit"`
}
```

The handler uses DecodeArgs, validates §11 bounds, returns a CareQuery value and never uses an operation or client. A nil operation must work. The router supplies the final projection per §11. CheckProvider requires a successful stored query case and rejects malformed/unknown arguments and attempted client use. Keep ordinary endpoint status, scope and transport cases for all HTTP handlers. Registration rejects any other stored operation or a competing source.

```go
// daemon
func ControlSocketPath(stateDir string) string

// package service
func FindTool(tools []Tool, name string) (Tool, bool)

// package tara
func (st Status) PrincipalID() string // the principal's id, "" when unknown

// package update
func IsRelease(v string) bool // whether v is a release version vMAJOR.MINOR.PATCH, leading v optional
```

## 8. The broker: what the router and the dashboard use

The router and the dashboard never use `*tara.Core` directly. They take this interface, which `*tara.Core` implements and `taratest.FakeBroker` fakes.

```go
// package tara
type Broker interface {
	Statuses() []Status // one per service, in Options.Services order
	Status(service string) (Status, error)
	// Enable and Disable record an audit row of kind "admin" with agent = by,
	// in the same transaction as the change.
	Enable(service, by string) error
	Disable(service, by string) error

	BeginLogin(service string, opt LoginOptions) (attemptID string, err error)
	Login(service string) LoginView
	CancelLogin(service string)
	CancelAttempt(service, attemptID string) bool
	SetCardEnabled(service, by string, enabled bool) error
	ClaimBrowser(service, attemptID, viewerID string) (authn.BrowserLaunch, error)
	SubmitBrowser(service, attemptID, viewerID string, result authn.BrowserResult) error

	Run(ctx context.Context, service, actorID string, hooks RunHooks,
		fn func(ctx context.Context, op *Op) (any, error),
	) (result any, subject Actor, err error)

	Actors(service string) ([]KnownActor, error) // from the cache
	Rediscover(ctx context.Context, service string) error
}

// RunHooks tell the caller what became of the operation. Any of them may be
// nil. For every call of Run exactly one of these happens:
//   - Reject is called once (the operation ended before Authorize was called);
//   - Authorize is called once and returns an error;
//   - Authorize is called once and returns nil, and then Finish is called once.
// No hook is called while the broker holds a lock.
type RunHooks struct {
	ToolName string
	Write bool
	// Reject is called when the operation will never reach Authorize: the
	// service is not connected, the queue is full, the caller gave up while it
	// was queued, the session went away, storage failed, or too little time is
	// left. It may be called on the caller's goroutine or on the worker's.
	Reject func(err error)
	// Authorize is called on the worker goroutine, when the operation is about
	// to start (not when it is queued). If it returns an error the operation
	// does not run, Finish is not called, and that error is returned.
	Authorize func(principal Actor) error
	// Finish is called exactly once for every operation whose Authorize
	// returned nil, after fn has returned or panicked and before the result is
	// handed to the caller — also when the caller has stopped waiting. What it
	// returns replaces the result and the error.
	Finish func(subject Actor, result any, err error) (any, error)
	// Confirmed runs fn with read-only authority, hands its result to Confirm
	// on the worker, and only when Confirm asks for dispatch runs Dispatch with
	// write authority for exactly one named mutation.
	Confirmed bool
	Confirm   func(subject, principal Actor, result any) (dispatch bool, err error)
	Dispatch  func(ctx context.Context, op *Op) (any, error)
}
```

`Run` executes `fn` as one exclusive operation on the service's session, with the session verified to resolve to `actorID` (`""` means the principal).

```go
type Options struct {
	Policies map[string]Policy
	Card CardSigner
	CardServices []string
	Store             *store.Store
	Services          []Service
	Clock             Clock             // nil means RealClock
	Transport         http.RoundTripper // nil means http.DefaultTransport
	TARABase          string            // "" means "https://tara.ria.ee"
	GovSSOHost        string            // "" means "govsso.ria.ee"
	AllowInsecureHTTP bool              // tests only: accept http origins and send Secure cookies over http
	Logger            *slog.Logger      // nil means discard
}

func New(opts Options) (*Core, error)

// Start launches one worker per service and begins background recovery of
// stored sessions. It returns at once.
func (c *Core) Start() error // reads stored state; fails only if the store cannot be read

// Close stops admitting operations, fails the queued ones, cancels login
// attempts, waits up to ShutdownGrace for running operations, then cancels
// what is left and waits for every goroutine. After Close returns nothing
// writes to the store.
func (c *Core) Close()

type State string

const (
	StateDisabled     State = "disabled"
	StateNotConnected State = "not_connected"
	StateRecovering   State = "recovering"
	StateLoggingIn    State = "logging_in"
	StateConnected    State = "connected"
)

type Status struct {
	Offers []authn.Offer
	ExpiryBasis string // reported, estimated or capped
	CardAvailable bool // card-capable binding and compatible helper present
	CardOn bool        // stored switch or -card-services
	CardForced bool    // named by -card-services; cannot be turned off
	CardEligible bool
	CardStop string
	CardLastAt time.Time
	CardLastResult string // fixed result word
	CardLocked bool         // shared host lock marker, even with no CardStop
	Service     string
	Title       string
	State       State
	Reason      string // for not_connected: "never", "expired", "unreadable"; else ""
	Principal   *Actor // nil when unknown
	ExpiresAt   time.Time
	RefreshedAt time.Time
	SessionGen  uint64 // active session generation; zero when none
	LastError   Code   // "" when the last refresh or recovery step succeeded
	Unsettled   bool
}

// tara/broker.go
type LoginMethod = authn.Method      // retain public constant names, add LoginSmartIDCode
type LoginSource uint8
const (
    Owner LoginSource = iota
    Agent
    AutomaticCard
    AgentCard // assistant login_with_card attempt, bound to token and enrolled person
)
type LoginOptions struct {
    Binding string
    Method LoginMethod
    Phone, IDCode string            // compatibility with internal owner fixtures only
    Source LoginSource
    TokenID int64                   // agent and AgentCard only
    ExpectedPrincipal string        // from trusted state
    JoinAttempt string              // AgentCard only: exact running attempt observed before joining
}
type LoginView struct {
    AttemptID, Binding, Provider string
    Method LoginMethod
    State, DeviceLink, ControlCode, Error string
    QRPNG, Code string              // bounded Base64 PNG, fixed error code
    Surface authn.Surface
    Need authn.InputKind
    Revision uint64
    Deadline, FrameUntil time.Time
    Source LoginSource              // internal consumers only
    StarterID int64                 // never serialize the internal view
    PinnedPersonID int64            // trusted internal reference only, E16-T3c
    PushRevision int64              // pinned contact revision of a stored push, trusted internal, E16-T3d
}

const (
    LoginSmartIDQR LoginMethod = "smartid-qr"
    LoginSmartIDCode LoginMethod = "smartid-code"
    LoginMobileID LoginMethod = "mobile-id"
    LoginIDCard LoginMethod = "id-card"
)
type CardSigner interface {
    Sign(context.Context, string, string) (cert, sig []byte, err error)
}
```

E19-T1 introduces selection, status, view and CancelAttempt. T3c adds the browser methods. Keep CancelLogin for trusted legacy callers. E16-T3c enables Agent. E17 enables AutomaticCard and, by the owner decision of 2026-12-28, AgentCard for the assistant `login_with_card` tool. E20 adds expiry basis and hook metadata. E17 adds card options and status. Update FakeBroker with each Broker change. Snapshot values are comparable, copy Status.Offers deeply. Never serialize LoginView wholesale. Preserve pending, verifying, done, failed and empty. A new stage advances Revision. A stale ID cannot cancel, claim or finish a replacement.

BeginLogin defaults to Owner. Only a trusted router supplies Agent, AgentCard, TokenID and ExpectedPrincipal. Before admitting, joining and publishing recheck the last enrolled principal, enabled service, offer and live authorization. An agent joins only a matching agent attempt, never replaces one. An AgentCard caller joins only a matching assistant card attempt and is authorized on its own token grant without MayLogin; it never replaces another attempt. Compare starter and expected identity under the publication guard before saving. Wrong person fails with “the login was confirmed by a different person”. A child grant grants no self data. Owner may enroll a new principal. Old grants then stop matching.

Before starting an agent, automatic or assistant card attempt resolve LoginPerson(service, expectedPrincipal) from prior enrollment. Capture the stable person reference as well as that service’s exact principal. Joining, viewer authorization, transmission and publication require the same current reference and principal. A stored push must also match its resolved contact code and revision. Owner-directed initial enrollment may use a manually entered code, which needs independent portal proof before storing the identity. Compare fresh portal evidence before inserting anything. Never create an identity and use the new row to justify its own authenticated match. Inside guarded saves recheck person, principal, contact when applicable, token/card authority and enabled state together. Reject a mismatch without changing prior sessions, registry, contacts, rights or actors.

POST /v1/login/{service} accepts only method and optional binding from E19-T7. Reject phone and id_code. Keep existing service metadata, add offers. Events carry attempt_id, binding, provider, method, state, surface, revision, deadline, frame_until, device_link or qr_png or control_code, code and safe error. Omit empty fields. Browser-required owner events may carry browser_required and browser_url once. NDJSON lines at most 256 KiB. Use attempt_id for DELETE and scoped events. Never stream raw browser launches or credentials. CLI flags -binding and -method are optional, -mobile-id remains an alias. Push input comes from the store. A selector-only request resolves only an unambiguous supported method.

E17 grants Runtime.CardProof exactly once to a selected local card offer on an opted-in service with a ready helper. Pin origin to TARA base or the reviewed native origin. Check cancellation, deadline and generation before dispatch. Never accept a caller-selected digest. Observe the helper protocol, exclusive transaction, durable lock and 3/3 guard in E17. The owner, an eligible automatic source and a bound AgentCard attempt may invoke it. Automatic reconnect stays eligible-only. The assistant `login_with_card` tool also accepts an enrolled owner when the switch is on, the token has a normal grant without MayLogin, a usable stored PIN1 exists, the broker and card are not locked or suspended, one attempt at a time is free and ten minutes have passed after a failure; it rechecks the effective grant before signing and again inside the publishing transaction, waits up to 50 seconds and joins a running attempt on a later authorized call. It never unlocks, changes the PIN or switch, chooses another method or enrolls. A terminal card failure of its attempt stores the same durable stop from enrolled or eligible, whether or not the caller is still there; a newer owner login or session wins and the automatic loop keeps its guarded predicate. If either the card or the broker is locked, refuse the request with a fixed reason and omit the card login hint.

## 9. Database

One file, `broker.db`, in the state directory. All times are Unix seconds (INTEGER). Schema version 1:

```sql
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE services (
	name    TEXT PRIMARY KEY,
	enabled INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE principals (
	service    TEXT PRIMARY KEY,
	id         TEXT NOT NULL,
	name       TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE sessions (
	service         TEXT PRIMARY KEY,
	user_agent      TEXT NOT NULL,
	cookies         TEXT NOT NULL,           -- JSON array of store.Cookie
	expires_at      INTEGER NOT NULL,
	refreshed_at    INTEGER NOT NULL,
	unsettled_since INTEGER,                 -- NULL when not flagged
	created_at      INTEGER NOT NULL
);

CREATE TABLE actors (
	service      TEXT NOT NULL,
	principal_id TEXT NOT NULL,
	id           TEXT NOT NULL,
	name         TEXT NOT NULL,
	kind         TEXT NOT NULL,
	relation     TEXT NOT NULL,
	switchable   TEXT NOT NULL CHECK (switchable IN ('yes','no','unknown')),
	checked_at   INTEGER NOT NULL,
	PRIMARY KEY (service, principal_id, id)
);

CREATE TABLE tokens (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	label      TEXT NOT NULL UNIQUE,
	hash       BLOB NOT NULL UNIQUE,         -- SHA-256 of the token string
	created_at INTEGER NOT NULL,
	revoked_at INTEGER                       -- NULL while valid
);

CREATE TABLE grants (
	token_id     INTEGER NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
	service      TEXT NOT NULL,
	principal_id TEXT NOT NULL,
	actor_id     TEXT NOT NULL,
	PRIMARY KEY (token_id, service, principal_id, actor_id)
);

CREATE TABLE admin (
	id            INTEGER PRIMARY KEY CHECK (id = 1),
	password_hash TEXT NOT NULL,
	updated_at    INTEGER NOT NULL
);

CREATE TABLE audit (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	at              INTEGER NOT NULL,
	kind            TEXT NOT NULL CHECK (kind IN ('call','denied','admin')),
	agent           TEXT NOT NULL,           -- token label, or "admin", or "cli"
	service         TEXT NOT NULL DEFAULT '',
	tool            TEXT NOT NULL DEFAULT '',
	requested_actor TEXT NOT NULL DEFAULT '',
	verified_actor  TEXT NOT NULL DEFAULT '',
	outcome         TEXT NOT NULL,           -- 'pending', 'ok', 'interrupted' or a tara.Code
	finished_at     INTEGER
);
CREATE INDEX audit_at ON audit(at);
```

A grant for self has actor_id equal to principal_id. The schema above is the initial migration. Apply the following increments exactly once in order, updating the schema version in the same transaction. Preserve v2 and v3 as implemented.

```sql
-- v2, E10
ALTER TABLE grants ADD COLUMN write INTEGER NOT NULL DEFAULT 0 CHECK (write IN (0, 1));
-- v3, E13
CREATE TABLE grant_tools (
	token_id INTEGER NOT NULL, service TEXT NOT NULL, principal_id TEXT NOT NULL, actor_id TEXT NOT NULL,
	tool TEXT NOT NULL, write INTEGER NOT NULL DEFAULT 0 CHECK (write IN (0, 1)),
	PRIMARY KEY (token_id, service, principal_id, actor_id, tool),
	FOREIGN KEY (token_id, service, principal_id, actor_id) REFERENCES grants(token_id, service, principal_id, actor_id) ON DELETE CASCADE
);
ALTER TABLE grants ADD COLUMN limited INTEGER NOT NULL DEFAULT 0 CHECK (limited IN (0, 1));
-- v4, E19-T2a. References are internal. Existing actor and grant keys stay unchanged.
CREATE TABLE known_identities (
    person_id INTEGER PRIMARY KEY AUTOINCREMENT,
    personal_code TEXT NOT NULL UNIQUE
        CHECK(length(personal_code)=11 AND personal_code NOT GLOB '*[^0-9]*'),
    name TEXT NOT NULL DEFAULT '',
    first_seen INTEGER NOT NULL,
    last_seen INTEGER NOT NULL CHECK(last_seen >= first_seen)
);
CREATE TABLE identity_sources (
    person_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    service TEXT NOT NULL,
    role TEXT NOT NULL CHECK(role IN ('principal','represented')),
    name TEXT NOT NULL DEFAULT '',
    name_at INTEGER NOT NULL DEFAULT 0,
    first_seen INTEGER NOT NULL,
    last_seen INTEGER NOT NULL CHECK(last_seen >= first_seen),
    PRIMARY KEY (person_id,service,role)
);
CREATE TABLE owner_contact (
    id INTEGER PRIMARY KEY CHECK(id=1),
    mode TEXT NOT NULL DEFAULT 'auto' CHECK(mode IN ('auto','selected','cleared')),
    person_id INTEGER REFERENCES known_identities(person_id),
    manual_code TEXT NOT NULL DEFAULT '',
    phone TEXT NOT NULL DEFAULT '',
    hint_person_id INTEGER REFERENCES known_identities(person_id),
    phone_hint TEXT NOT NULL DEFAULT '',
    revision INTEGER NOT NULL DEFAULT 1 CHECK(revision > 0),
    CHECK((mode='selected' AND ((person_id IS NOT NULL AND manual_code='') OR
          (person_id IS NULL AND length(manual_code)=11 AND manual_code NOT GLOB '*[^0-9]*')))
          OR (mode<>'selected' AND person_id IS NULL AND manual_code='' AND phone='')),
    CHECK((hint_person_id IS NULL AND phone_hint='') OR
          (hint_person_id IS NOT NULL AND phone_hint<>'' AND mode<>'cleared'))
);
INSERT INTO owner_contact(id) VALUES(1);
CREATE TABLE care_assignments (
    assignment_id INTEGER PRIMARY KEY AUTOINCREMENT,
    person_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    source TEXT NOT NULL,
    gp_code TEXT NOT NULL CHECK(gp_code <> ''),
    gp_name TEXT NOT NULL,
    gp_list TEXT NOT NULL,
    valid_from INTEGER NOT NULL,
    valid_to INTEGER,
    last_checked_at INTEGER NOT NULL,
    changed_at INTEGER,
    check_seq INTEGER NOT NULL DEFAULT 1,
    CHECK(last_checked_at >= valid_from),
    CHECK(valid_to IS NULL OR valid_to = last_checked_at)
);
CREATE UNIQUE INDEX one_current_gp ON care_assignments(person_id,source) WHERE valid_to IS NULL;
CREATE INDEX care_by_person ON care_assignments(person_id,source,assignment_id);
CREATE TABLE care_routes (
    route_id INTEGER PRIMARY KEY AUTOINCREMENT,
    assignment_id INTEGER NOT NULL REFERENCES care_assignments(assignment_id),
    practice_reg TEXT NOT NULL CHECK(length(practice_reg)=8 AND practice_reg NOT GLOB '*[^0-9]*'),
    practice_name TEXT NOT NULL,
    platform_code TEXT NOT NULL DEFAULT '',
    platform_name TEXT NOT NULL DEFAULT '',
    platform_host TEXT NOT NULL DEFAULT '',
    first_seen INTEGER NOT NULL,
    last_seen INTEGER NOT NULL CHECK(last_seen >= first_seen),
    stale_hint INTEGER NOT NULL DEFAULT 0 CHECK(stale_hint IN (0,1))
);
CREATE INDEX routes_by_assignment ON care_routes(assignment_id,route_id);
CREATE TABLE care_targets (
    route_id INTEGER NOT NULL REFERENCES care_routes(route_id),
    service TEXT NOT NULL,
    local_practice TEXT NOT NULL,
    local_gp TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (route_id,service)
);
CREATE TABLE grant_rules (
    rule_id INTEGER PRIMARY KEY,
    token_id INTEGER NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
    service TEXT NOT NULL,
    selector TEXT NOT NULL CHECK(selector IN ('self','person','all_represented')),
    person_id INTEGER REFERENCES known_identities(person_id),
    owner_id INTEGER REFERENCES known_identities(person_id),
    write INTEGER NOT NULL DEFAULT 0 CHECK(write IN (0,1)),
    limited INTEGER NOT NULL DEFAULT 0 CHECK(limited IN (0,1)),
    CHECK((selector='person') = (person_id IS NOT NULL))
);
CREATE UNIQUE INDEX one_grant_rule ON grant_rules(token_id,service,selector,coalesce(person_id,0));
CREATE TABLE grant_rule_tools (
    rule_id INTEGER NOT NULL REFERENCES grant_rules(rule_id) ON DELETE CASCADE,
    tool TEXT NOT NULL,
    write INTEGER NOT NULL DEFAULT 0 CHECK(write IN (0,1)),
    PRIMARY KEY (rule_id,tool)
);
CREATE TABLE grant_scope (
    service TEXT PRIMARY KEY,
    owner_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    roster_ready INTEGER NOT NULL DEFAULT 0 CHECK(roster_ready IN (0,1))
);
CREATE TABLE owner_care (
    revision INTEGER PRIMARY KEY AUTOINCREMENT,
    person_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    owner_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    recorded_at INTEGER NOT NULL,
    gp_name TEXT NOT NULL DEFAULT '',
    practice_name TEXT NOT NULL DEFAULT '',
    platform_host TEXT NOT NULL DEFAULT '',
    cleared INTEGER NOT NULL DEFAULT 0 CHECK(cleared IN (0,1)),
    CHECK((cleared=1 AND gp_name='' AND practice_name='' AND platform_host='')
       OR (cleared=0 AND gp_name<>''))
);
CREATE INDEX owner_care_history ON owner_care(owner_id,person_id,revision);
CREATE TABLE practitioner_refusals (
    owner_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    person_id INTEGER NOT NULL REFERENCES known_identities(person_id),
    refused_at INTEGER NOT NULL,
    PRIMARY KEY (owner_id,person_id)
);

-- v5, E16-T3a
ALTER TABLE tokens ADD COLUMN may_login INTEGER NOT NULL DEFAULT 0 CHECK(may_login IN (0,1));
-- v6, E20-T1
ALTER TABLE sessions ADD COLUMN binding TEXT;
ALTER TABLE sessions ADD COLUMN auth_at INTEGER;
-- v7, dashboard services list (design/services-list)
ALTER TABLE services ADD COLUMN favorite INTEGER NOT NULL DEFAULT 0 CHECK(favorite IN (0,1));
-- v8, E17-T3b
ALTER TABLE services ADD COLUMN card_owner TEXT NOT NULL DEFAULT '';
ALTER TABLE services ADD COLUMN card_state TEXT NOT NULL DEFAULT 'off'
    CHECK(card_state IN ('off','enrolled','eligible','suspended'));
ALTER TABLE services ADD COLUMN card_stop TEXT NOT NULL DEFAULT '';
-- v9, E24 booking contact
ALTER TABLE owner_contact ADD COLUMN email TEXT NOT NULL DEFAULT '';
-- v10, landing secret with the session
ALTER TABLE sessions ADD COLUMN landing_value TEXT;
-- v11, landing secret origin with the session
ALTER TABLE sessions ADD COLUMN landing_origin TEXT;
-- v12, per-portal ID card switch and last fixed card login result
ALTER TABLE services ADD COLUMN card_enabled INTEGER NOT NULL DEFAULT 0 CHECK(card_enabled IN (0,1));
ALTER TABLE services ADD COLUMN card_last_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE services ADD COLUMN card_last_result TEXT NOT NULL DEFAULT '';
-- v13, task 062: the password-wrapped data key
CREATE TABLE data_key (
	key_id     TEXT NOT NULL,
	iterations INTEGER NOT NULL,
	salt       BLOB NOT NULL,
	nonce      BLOB NOT NULL,
	wrapped    BLOB NOT NULL,
	id         INTEGER PRIMARY KEY CHECK (id = 1)
);
-- v14, task 059: the encrypted ID card PIN1 row
CREATE TABLE card_pin (
	id         INTEGER PRIMARY KEY CHECK (id = 1),
	ciphertext TEXT NOT NULL,
	updated_at INTEGER NOT NULL
);
-- v15, task 046: the fixed audit action word
ALTER TABLE audit ADD COLUMN action TEXT NOT NULL DEFAULT '';
-- v16, task 060: the one-time session encryption marker
INSERT INTO meta(key, value) VALUES('session_encryption', 'pending')
ON CONFLICT(key) DO NOTHING;
```

Version 13 also writes the durable marker `meta.data_key_initialized = '1'` in the same transaction as the first `data_key` row. A missing marker with existing encrypted rows still counts as initialized. Encrypted values carry the prefix `tbenc:v1:` and every table and column that holds one is registered in `store.encryptedColumns` (`sessions.cookies`, `sessions.landing_value` and `card_pin.ciphertext`); a test scans the schema and fails on an unregistered encrypted value. Associated data names the purpose, column and row: the card PIN uses `tara-broker:card-pin:v1`, session cookies use `tara-broker:session:cookies:v1:<service>` and the landing value uses `tara-broker:session:landing:v1:<service>`. The open 32-byte data key lives only in daemon memory through `store.Keyring` (`Encrypt(plaintext, aad)`, `Decrypt(payload, aad)`, `Locked()`); store encryption reads an immutable key snapshot without taking the keyring lock while holding a store transaction. No OS secret store is used. The daemon's one unlock function returns only these fixed results: unlocked, wrong password, wait N seconds, no password set, recovery needed; "unlocked" is reported only after every registered unlock step succeeded, and a failing step leaves the broker locked without counting as a wrong password try.

Schema v16 starts the one-time session encryption takeover: `meta.session_encryption` is `pending` until the first unlock encrypts legacy plaintext `sessions.cookies` and `sessions.landing_value` values, reads them back and replaces them in one transaction that records `done`. While locked the rows stay unchanged and no session is used or saved. Once the marker is `done`, missing or damaged prefixes and plaintext put back are a nonfatal `store.ErrSecretUnreadable` result: the row and card state stay, it is never `ErrCorrupt`, deleted or suspended, and a successful new login replaces it. A payload that decrypts but is malformed stays `ErrCorrupt`.

```go
// store, add MayLogin bool to Token, Binding string, AuthAt int64, LandingValue string and LandingOrigin string to Session.
// LandingValue is the captured landing secret and LandingOrigin its canonical portal origin;
// both are nullable and never echoed in an error.
// Existing E10/E13 Grant.Write and Grant.Tools []ToolAccess stay in force.
// store, E19-T2a onward. These structs are private to the application, never wire DTOs.
type IdentitySource struct {
    Service, Role, Name string
    FirstSeen, LastSeen int64
}
type KnownIdentity struct {
    PersonID int64
    IDCode, Name string
    FirstSeen, LastSeen int64
    Sources []IdentitySource
}
func (s *Store) KnownIdentities() ([]KnownIdentity, error)
func (s *Store) KnownIdentity(idCode string) (KnownIdentity, error)
func (s *Store) LoginPerson(service, principalID string) (int64, error)
func (s *Store) ObservePerson(service, principalID string, row ActorRow, phoneHint string) error

// Add to store.Session for login writes only. Never serialize these as session columns.
// LoginPerson bool   // CompleteLogin proved a person with a canonical Estonian code
// ExpectedPersonID int64 // nonpersisted, required by agent and automatic guarded saves
// PhoneHint string   // optional unconfirmed self suggestion
type OwnerContact struct {
    IDCode, Phone string
    PersonID, Revision int64
    Mode string
}
type ContactForm struct {
    Contact OwnerContact
    Candidates []KnownIdentity
    PhoneHint string
}
func (s *Store) ContactForm() (ContactForm, error)
func (s *Store) OwnerContact() (OwnerContact, error)
func (s *Store) SaveOwnerContact(c OwnerContact, at int64) error
func (s *Store) ClearOwnerContact(revision, at int64) error
type Access struct { Grants []Grant; MayLogin bool }
func (s *Store) CreateTokenWithAccess(label string, hash []byte, a Access, at int64, audit *AuditRow) (Token, error)
func (s *Store) ReplaceAccess(id int64, a Access, at int64, audit *AuditRow) error
func (s *Store) CanLogin(id int64, service, principal string) (bool, error)
func (s *Store) CanCardLogin(id int64, service, principal string) (bool, error)
func (s *Store) SaveAgentLogin(p Principal, sess Session, tokenID, contactRevision int64) error
func (s *Store) SaveAgentCardLogin(p Principal, sess Session, tokenID int64) error
func (s *Store) GuardAgentCardStop(service, owner, stop string, startedAt int64) (bool, error)
func (s *Store) UpdateSessionState(row Session) error
type CardState struct { Owner, State, Stop string; Enabled bool; LastAt int64; LastResult string }
func (s *Store) CardState(service string) (CardState, error)
func (s *Store) CardEnabled(service string) (bool, error)
func (s *Store) SetCardEnabled(service string, enabled bool, audit *AuditRow) error
func (s *Store) SetCardState(service string, state CardState) error
func (s *Store) RecordCardResult(service, result string, at int64) error
func (s *Store) SaveCardLogin(p Principal, sess Session, automatic bool) error
```

### Registry and owner contact (E19)

One owner per private state dir (0700), database and sidecars owner-only (0600). E19-T2a applies all v4 DDL and seeds already known identities within the same migration. Use the existing authenticated health, fines and eesti principals with valid Estonian person codes and the health person actors with valid codes. Ignore organizations and ambiguous keys. Use existing updated_at and checked_at for historical bounds. Incoming fresh actor observations use their new time before prior switch metadata is restored. No external lookup, synthetic login, rewriting of existing IDs, grant/history migration or care inference during upgrade.

KnownIdentities returns copies sorted by PersonID with sources sorted by service and role. KnownIdentity and LoginPerson return ErrNotFound for missing evidence. LoginPerson requires the current principal row for this service plus its authenticated principal source, never a represented-only row. ObservePerson takes the existing ActorRow and its CheckedAt inside the generation guard. Require the current principal and verified subject scope. Private transaction helpers are shared by all session saves, actor replacement and guarded observations. Never re-enter the store mutex from a transaction. Session.LoginPerson and Session.PhoneHint are write-only metadata from the verified login, never persisted in session columns.

Resolve auto mode from distinct known persons matching current stored principal rows with their own principal source. A single candidate supplies the personal code immediately, even when discovered elsewhere. Zero means setup and multiple means explicit owner selection. Represented-only observations cannot become default owners. In selected mode resolve person_id or use an explicit manual code until independently learned. Convert an exact manual match to a reference on successful portal proof. Contact entry alone cannot create a known person. Preserve explicit choices across conflicting evidence. Cleared mode supplies no inputs across login, rediscovery or restart until explicit owner action. Do not delete the registry on clear.

SaveOwnerContact and ClearOwnerContact are admin-only compare-and-swap writes with the submitted revision. A positive PersonID selects a current proven owner candidate and the code comes only from the store. A manual code is allowed for missing details. Reject conflicting selectors, ambiguous selection and stale form submissions. Save in selected mode. Blank phone removes the phone. A phone must be E.164, plus then 8–15 digits, nonzero first digit. Store a valid verified self suggestion separately for only the matching owner. Never send it until explicitly confirmed. Do not carry a previously confirmed phone to a different person. Clear removes the code selection, manual value, confirmed phone and hint, switches mode to cleared and suppresses future hints until restore. Start revision at 1. Increment in the same transaction on save, clear, change of effective automatic owner or candidate set, or change of displayed hint. Do not increment on an unchanged sighting. Zero remains reserved for attempts without stored inputs.

GET /login-details on the authenticated admin page may display learned names, codes and owner contact values. ContactForm is an internal view model, never a general GET API. POST requires admin session, Origin, CSRF, a bounded form, action and expected revision. Save accepts person_id or manual id_code, optional phone and affirmative confirmation of any suggested number. Resolve a known ID server-side. On an owner change require fresh phone confirmation for that person. Clear and restore never echo credentials into URLs. Use no-store, escaped HTML, clean redirects and fixed validation errors. The same transaction records only login-details-save or login-details-clear as a fixed admin event. No contact or registry values in diagnostics, installer, control socket, public viewer or authentication MCP responses. Existing authorized portal identity results retain their values.

For new call and denied rows and identity-bearing admin events, translate actor columns before binding SQL. Store an empty implicit field unchanged, `person:<internal decimal person_id>` for a proven person, otherwise `unresolved`. Resolve raw actor codes inside the same transaction. Do not accept client-supplied reference strings. Preserve unrelated token-management label columns. AuditBegin, AuditEvent, AuditFinish and insertAudit share the rule. Resolve references on the authenticated dashboard only. Keep historical rows readable without rewriting them. No raw identity, doctor, practice, platform, phone, clinical content or credentials in new audit or log fields, broker URLs or control traffic.

MayLogin defaults false. Preserve CreateToken default and ReplaceGrants flag in the same transaction. Access changes include all grants, tool limits and audit. Tools nil means every tool, non-nil empty is invalid. Limited Write is aggregate only. Saving MayLogin does not require connection. CanLogin requires an unrevoked token with flag and at least one effective grant bound to the current verified principal on an enabled service. An unresolved selector cannot start login. Guarded SaveAgentLogin repeats it inside the write transaction plus proposed owner and contact revision (zero only for a non-push). The new session and principal commit together. Never substitute the joiner for the starter. CanLogin requires the matching principal source in the registry. SaveAgentLogin and automatic SaveCardLogin require the same nonzero Session.ExpectedPersonID captured before starting. Compare the authenticated code to that identity and the service principal in the write transaction before recording any new observation. CanCardLogin is the same normal grant predicate without MayLogin; it authorizes the assistant card tool and its joins. SaveAgentCardLogin requires the exact enrolled owner, state enrolled or eligible, nonzero ExpectedPersonID and repeats CanCardLogin in the same publish transaction; it never changes the owner or enrolls.

UpdateSessionState updates exactly one existing session including cookies, expiry, refreshed_at and unsettled_since, preserving original creation, binding, authentication time, landing_value and landing_origin. Legacy null binding requires a single known historic route. For capped legacy sessions use created_at less LoginTimeout. No clock reset during recovery. Keep dirty state until commit. The v9 to v10 migration adds landing_value and v10 to v11 adds landing_origin; both keep every existing session and row. The v11 to v12 migration adds the per-portal card switch and last result columns with off/zero/empty defaults and keeps every row.

An opted-in owner login enrolls the verified card_owner. A confirmed expiry or proven hard cap changes enrolled to eligible atomically with session removal. Manual cancellation or incompatible owner suspends, and a terminal owner card failure suspends an enrolled or eligible portal with its fixed stop code before exposing the failed attempt, preserving any existing stop; disable clears card state together with the session. Re-enabling never enrolls. SaveCardLogin checks enabled, owner and eligibility for automatic attempts in the save transaction; the loop keeps its eligible-only predicate. A terminal card failure of an AgentCard attempt is stored through GuardAgentCardStop from enrolled or eligible as well, whatever session row exists; a newer owner login or session still wins and an older stale row is removed. GuardCardStop keeps the loop's eligible and no-session predicate. Persist stop reasons as fixed codes. The ID card PIN1 is stored only as one encrypted `card_pin` row (NEVER in plain form, logs, audit, dashboard, socket, agent or errors), written only after a successful dashboard owner card login and replaced only by a later successful login; a wrong stored PIN deletes the row, while a wrong newly entered candidate leaves an earlier row. A row that cannot be decrypted stops card login with a plain reason without touching the card and stays until replaced or deleted by the owner. The old private card.pin is never read; card.lock remains a durable separate file.

The dashboard switch `card_enabled` is per portal and independent of the `-card-services` flag. Effective card availability is a card-capable binding plus compatible helper, and the switch is on when stored on or named by the flag. A flag-named portal reports `CardForced` and cannot turn off. Turning the switch on enrolls nobody; the next successful owner login enrolls. Turning it off clears card_owner, card_state, card_stop and cancels a running card attempt; it never touches the shared card.lock. Only authenticated owner dashboard POST `/services/{name}/card` changes it; there is no control-socket, MCP or agent path, and the assistant `login_with_card` tool never changes it. A flag name remains validated at daemon start, while helper discovery runs even with an empty flag; without a compatible helper Core receives no signer. Every owner, background or assistant card login records one fixed result word and Unix time through Store.RecordCardResult, including cancellations by disable or shutdown while the attempt is active; an older timestamp never replaces a newer result. Suspensions and the shared lock survive restart; the dashboard shows the last result and the global lock reason even when CardStop is empty, and its stop instructions distinguish the shared unlock from clearing a portal suspension by owner login or the portal switch.

```go
// package store
type Cookie struct {
	Issuer string `json:"issuer,omitempty"` // trusted origin, E20-T4
	Name     string `json:"name"`
	Value    string `json:"value"`
	Domain   string `json:"domain"`    // host the cookie belongs to, lower case, no leading dot
	HostOnly bool   `json:"host_only"` // true: sent only to exactly Domain
	Path     string `json:"path"`
	Secure   bool   `json:"secure"`
	HTTPOnly bool   `json:"http_only"`
	Expires  int64  `json:"expires"`   // Unix seconds; 0 means session cookie
}
```

E19-T3c captures the owner contact revision on admission of a stored push. Clear or edit invalidates pending use. Recheck before initial submission and before every subsequent transmission of personal data. Stop polling if it changes. Already delivered prompts cannot be withdrawn. For an owner stored push use SaveOwnerLogin(p Principal, sess Session, contactRevision int64) error on *store.Store with a revision check in the save transaction. For owner QR retain SaveLogin. From E17-T3b pass enrollment intent in a new nonpersisted Session.EnrollCard bool on both owner paths. Card enrollment is bound to the successfully verified principal, never inferred from the presence of a session. A change to a different owner requires fresh explicit enrollment.

Use the E2 API with the additions above. Keep existing audit kinds. Add fixed outcomes partial and delivery_unknown for clinical deliveries. No schema change for outcome strings.

### Grant selection and activation (E19-T8a–T9b)

Grant configuration is local. The catalog determines selectable services and tools. Use the shared identities for named people, even when the target has never seen them. Always offer SELF and All represented persons, even with no registry rows or target principal. Neither target enablement nor a live session, target actor list or preexisting principal is a prerequisite for saving. Never contact a portal to render or validate this form.

```go
// store, append to Grant after the existing fields
// Selector string    // "" for a legacy exact triple, otherwise one of the values below
// PersonID int64     // registry reference for person only
// OwnerID int64      // immutable after binding, zero only until first owner enrollment
const (
    GrantSelf = "self"
    GrantPerson = "person"
    GrantAllRepresented = "all_represented"
)
func (s *Store) EffectiveGrants(tokenID int64) ([]Grant, error)
func (s *Store) ConfirmGrantScope(service, principalID string) error
```

Existing triples remain in grants and grant_tools. New selectors have empty PrincipalID and ActorID on the configuration DTO and live in grant_rules and grant_rule_tools. References are registry keys, never pattern strings in actor fields. GrantsOf returns editable configuration including dormant rows. CreateToken, ReplaceGrants and subsequently CreateTokenWithAccess and ReplaceAccess persist both kinds, limits, pins and audit atomically. Reject duplicate keys, missing registry references, bad selectors, writes without a grant and empty limited sets. Preserve the existing nil-tools versus limited-tools convention. Keep the installer’s existing exact-grant API. A selector is not a new installer or MCP input.

On creation pin to the selected verified owner or sole verified owner known across the broker, independent of the target. Where multiple owners are plausible show an explicit owner choice, never guess. With no verified owner, accept an unbound rule and atomically pin it to the first successful human owner enrollment in this single-owner registry. A typed contact alone, agent, card retry, actor discovery or child cannot establish that first owner. Server-validate the reference and preserve the original pin on edits. Require explicit removal and new issuance to change a bound owner. Never transfer existing permissions on account change. Explain that all_represented covers future represented people too.

On verified login or recovery confirm the exact current service principal and registry person in grant_scope. Reuse the login transaction. Start with roster_ready false until successful principal-scoped ReplaceActors in this generation. Reset on a new login, disable, principal change or invalidated roster. Ignore duplicate or stale callbacks. Mark ready only inside the successful actor-cache transaction. No stale actors during recovery. A newly connected self-only portal can match SELF without discovery. Initial v4 upgrade must not activate new rules from cached actors alone.

EffectiveGrants reads a consistent snapshot. Return legacy exact grants under their existing rules and expand each selector separately into ordinary exact local triples, with a matching enabled service, current verified owner scope and same owner pin. Never return an unresolved selector as a wildcard triple. SELF is the pinned authenticated principal. Person requires the exact same registry code as the principal or a currently discovered eligible represented person on that service. All represented persons dynamically covers every such non-self person, never companies, refused, unsupported, removed or merely globally known people. Unknown switchability still requires the ordinary switch and live read-back before data access. Only successful current discovery establishes represented membership. Removed actors stop matching immediately. Reconnection to the same owner re-evaluates the rules automatically.

Use EffectiveGrants at token resolution and execution-time reload. A live data call still needs a connected session. Never-connected or disabled selectors have no authorization effect. After a successful binding ordinary disconnection keeps the last confirmed scope for the existing stored care read and separately authorized same-person re-login only. Never let MayLogin perform first enrollment, enable a service or authenticate a missing principal. CanLogin and SaveAgentLogin use the identical effective predicate inside their own transactions, including an unrevoked token, flag, enabled service, known matching principal and at least one matched actor grant. A service with no represented matches cannot authorize through an empty all_represented set.

Union overlapping grants per exact actor and actual tool. A tool is allowed only if at least one matching rule independently permits that tool and, for mutations, its write bit. Never merge broad read and a narrow write into broad write. Keep display, list, describe, care projection and call consistent. Recheck at execution after edits, revocation, disable or identity change. Keep grant form CSRF, catalog/tool validation, stale-edit detection and explicit removable dormant rows. A connection change alone cannot invalidate a form. No rendering, submission, activation or rebinding fires a login, doctor message or portal request.

### Care history and hints (E19-T10)

```go
// store. No import of tara, HTTP or plugin packages.
type CareRecord struct {
    AssignmentID, RouteID, PersonID, CheckSeq int64
    Source, GPCode, GPName, GPList string
    PracticeReg, PracticeName string
    PlatformCode, PlatformName, PlatformHost string
    ValidFrom, LastCheckedAt, FirstSeen, LastSeen int64
    ValidTo, ChangedAt *int64
    StaleHint bool
}
type CarePage struct {
    Current *CareRecord
    Previous []CareRecord
    NextBefore int64 // 0 means no older route
}
func (s *Store) RecordCare(service, principalID, actorID string, data CareRecord, at int64) error
func (s *Store) CareHistory(personID int64, source string, before int64, limit int) (CarePage, error)
type PracticeCheck struct {
    PersonID, AssignmentID, RouteID, CheckSeq int64
    Service, LocalPractice, LocalGP string
    PracticeReg, GPCode, Membership string
}
func (s *Store) ApplyPracticeEvidence(check PracticeCheck) error
// T10l–n. Actor and principal come from verified Health scope.
func (s *Store) RecordPractitionerRefusal(principalID, actorID string, at int64) error
type CareStatement struct {
    Revision, RecordedAt int64
    GPName, PracticeName, PlatformHost string
    Cleared bool
}
func (s *Store) OwnerCare(ownerID, personID int64) (latest CareStatement, eligible bool, err error)
func (s *Store) SaveOwnerCare(ownerID, personID, expectedRevision int64, edit CareStatement) error
```

ReportPractitionerRefusal is scoped like ReportCare. Only a practitioner-specific CodeResourceDenied after HF1 op.Refusal has confirmed a live session qualifies. Reuse that operation’s decision. No additional probe. No inference from aggregate errors, unclassified 401/403, switch failures, a missing platform, other refused endpoints, expired sessions or incomplete data. Record only for the verified Health owner and subject in the same generation. Advance refused_at monotonically. Leave any open GP, hint, check dates and history untouched. A subsequent accepted Health practitioner observation clears the refusal for the pair atomically and takes precedence over any manual entry.

OwnerCare returns eligibility only for the current authorized Health owner and patient pair with a confirmed practitioner refusal and no open Health assignment. Revision zero means no statement. SaveOwnerCare rechecks the same conditions and latest revision transactionally. Append a revision with injected time and a fixed opaque admin audit. Require a trimmed nonempty GP name and allow a practice name, at most 200 UTF-8 bytes per field without controls. Optional host must be a normalized bare DNS host per §6. Clear appends an empty tombstone. Never accept caller-supplied timestamps or a person outside the current owner’s scope. The authenticated dashboard POST `/care` requires CSRF and server-side owner resolution. No public read or agent edit. Owner input and public lists cannot create a verified assignment, change notice, grant or representation. The initial self-only plugins may only report verified hints. Independent proof of a child's relationship and active patient would be required for future provider fallback.

RecordCare accepts only observation fields in data. Core supplies service, principal and actual verified actor. Resolve the matching person and current source scope under the generation guard and in one write transaction. Membership requires the source principal itself or its currently permitted represented actor. Use the injected clock. Older observations cannot supersede newer ones. Serialize equal-second updates by insertion order. Use the unique partial index for one current assignment per person and source. No deletion on disconnect, disable, cache eviction or contact reset.

1. The first valid observation inserts an assignment with valid_from and last_checked_at equal to the check time, valid_to NULL, changed_at NULL, plus its first route. No change notice on initial discovery.
2. Same GP code updates last_checked_at, GP display fields and check_seq and clears the hint. A repeated route updates its last_seen and spelling. A new practice registration, platform host or platform code adds a new route under this assignment, preserving the previous route and its last positive observation. The latest route_id for the open assignment is current. No GP change notice for a route-only change. The platform may be unknown. Never infer a different GP from changed metadata.
3. Only a different GP code in valid Health evidence sets the old valid_to to its last positive last_checked_at. Open a new assignment with changed_at equal to the first observation of this change. Preserve old rows even when returning to a previous GP. The interval boundaries are observations, not guessed legal effective times. Clear the prior hint when superseding. The latest actual changed_at remains visible across repeated checks and restarts.
4. An active assignment has no TTL. Timeouts, invalid or missing GP data, denial and elapsed time never close it or advance last_checked_at. History is all noncurrent routes in descending route_id order, including earlier routes of the current GP. Page by exclusive before route ID scoped to this person and source. Never store an inferred plugin as a substitute for platform evidence.
5. On a target operation core snapshots the verified person, matched plugin and current assignment/route/check_seq before the data request. Check these again in the write transaction. Prior trusted local practice keys can be linked to that route only from reviewed same-namespace evidence, such as a matching national practice registration. Use the private care_targets row for that proof. A proven different current GP/practice or explicit former membership of that exact clinic sets only stale_hint. Do not compare unrelated local identifiers, treat open:false or missing membership as departure, or guess from a single available clinic. A later valid Health check clears or confirms. Never change selection or trigger a read from a hint. Historical matches and stale hints confer no rights.

## 10. Tokens and passwords

- Agent token: the string `tb_` followed by 32 random bytes from `crypto/rand`, encoded with `base64.RawURLEncoding` (43 characters, 46 in total). Stored as `sha256.Sum256([]byte(token))`. Shown to the owner once. Both the router and the dashboard need these, so they live in package `tara`:
  ```go
  func NewAgentToken() (token string, hash []byte, err error)
  func HashAgentToken(token string) []byte
  ```
- Admin password hash (functions `dashboard.HashPassword` and `dashboard.CheckPassword`): PBKDF2-HMAC-SHA256 from the standard library package `crypto/pbkdf2`, 600000 iterations, 16-byte random salt, 32-byte key. Stored as the string `pbkdf2-sha256$600000$<salt base64 raw std>$<key base64 raw std>`. Compared with `subtle.ConstantTimeCompare`.
- Data key and lock (task 062): one random 32-byte data key is wrapped with AES-256-GCM under PBKDF2-SHA256 of the admin password with its own random salt, iteration count and key identifier, all stored in `data_key`. The same key encrypts the stored ID card PIN1 (`card_pin.ciphertext`) and the stored session secrets (`sessions.cookies` and `sessions.landing_value`) inside `store`, so callers keep plain values in memory. The password hash salt and output are never reused. The key is created at first setup or first unlock after an update only when the store has no encrypted value anywhere; afterward it is opened only by a successful password login (the daemon's one unlock function) and stays in memory only, so every start, update or reboot begins locked. Automatic creation never runs when the marker exists or any registered encrypted row exists: a missing wrapper then needs explicit authenticated recovery with CSRF and confirmation, and never deletes encrypted rows. Password change while the old password is known re-wraps the same key in the same transaction as the new hash. A CLI reset after confirmation leaves the old wrapper so the previous password can rewrap it, or the owner can confirm the current password and explicitly create a new key that deletes nothing. The locked state is shown on the dashboard, in `GET /v1/services` and in MCP answers that need a secret, with the fixed sentence `the broker is locked, the owner must enter the password`; grants, audit, settings and `list_services` keep working. A copy of the database can be attacked offline by guessing the password, so its strength matters; root on the running machine can read the open data key. While locked no stored session is used, checked, kept alive or deleted, no login or card login starts, and `store.Open` and daemon start do not fail. The password is never logged, stored or put in audit.
- Control-socket unlock (task 061): `GET /v1/services` carries the additive `locked` and `locked_message` fields while the broker is locked (both omitted when unlocked); the fixed message is `the broker is locked, the owner must enter the password`. `POST /v1/unlock` on the unix control socket only takes `{"password":"..."}` (4 KiB bound, only that field, no query, strict JSON) and calls the daemon's one unlock function. Its fixed JSON answers are `200 {"status":"unlocked"}`, `401 {"status":"wrong_password"}`, `429 {"status":"wait","wait_seconds":N}` with `Retry-After`, `409 {"status":"no_password"}` and `409 {"status":"recovery_needed"}`. It shares the dashboard's five-wrong-tries-per-60-seconds counter; unlocking opens no dashboard session and sets no cookie; the password is never logged, audited or echoed; the dashboard port and MCP port have no unlock route. An older daemon lacks the route and fields, and the tray app then behaves as before.

## 11. MCP surface

One stateless endpoint `/mcp`. The three base tools remain. Add both login tools only for a freshly resolved MayLogin token with Live configured. Add `login_with_card` on both server variants only when the daemon has a compatible card helper; it needs no MayLogin flag and no Live viewer issuer.

| Tool | Arguments | Result |
| --- | --- | --- |
| `list_services` | none | `{"services":[{"name","title","state","actors":[{"id","name","relation"}]}]}` — only services and actors the token is granted |
| `describe_service` | `service` (string, required) | `{"name","title","tools":[{"name","description","input_schema","output_schema"}]}`; `output_schema` is omitted when the tool has none |
| `call` | `service` (string, required), `tool` (string, required), `args` (object, optional), `as` (string, optional: an actor id) | `{"subject":{"id","name"},"data":<tool result>}` |
| `login` | service required, binding and method optional | state, surface, optional url, qr_text, control_code, note and next |
| `login_status` | service required | state, optional fresh qr_text, control_code or fixed error |
| `login_with_card` | service required, closed schema | `{"state":"connected"}` or `{"state":"in_progress"}`, otherwise a fixed reason error and no personal or card data |

A confirmed tool's published `input_schema` carries the shared closed argument pair `confirm` (boolean) and `confirmation_id` (string). A preview call returns `{"subject":{"id","name"},"data":{"preview":<public preview>,"confirmation_id":"<id>"}}`; choices return `{"subject":{"id","name"},"data":{"choices":<list>}}` with no id. A confirming call with `confirm:true` and the matching id returns the dispatch receipt in `data`.

Use two immutable MCP server variants, selected in the request factory. Add permitted offers to list_services for eligible callers and write and optional effect to describe_service. Preserve E13 visibility. Strictly reject all caller-supplied login inputs, unknown/duplicate keys, card, ungranted, disabled, missing principal and unsupported selection. Default QR only. Already connected yields no URL. Use CanLogin for starter and viewer on access, require the stored personal code to match the pinned person for a direct push. Agent login may itself send a supported stored push. No extra owner action before the phone prompt. A 4-digit control_code is a comparison value distinct from contact fields.

`login_with_card` admits only a token with a normal grant on the enrolled person for an enabled, card-capable service whose owner switch is on and whose stored card state is enrolled or eligible, never off or suspended. It refuses while the broker is locked, the card lock or suspension is present, no usable stored PIN1 exists, another attempt is busy or less than ten minutes have passed after a failure on that portal across tokens. It never unlocks, changes the PIN or switch, chooses another method or enrols. If a stored session exists, it checks it with the portal first; a live session answers connected without using the card, and an unclear check signs nothing and gives a fixed reason. Otherwise it starts or joins the broker's own AgentCard attempt, waits up to 50 seconds and then answers in progress; a later authorized call joins the running attempt. The router audits which token asked, the service and the result, and the core records a fixed completion row; login_status and viewer links never show this attempt. A portal tool answering not_connected mentions `login_with_card` only when this token could use the tool right now. A terminal card failure stores the durable stop through the guarded assistant stop path, using the shared signer terminal classification separate from the display result; a different authenticated person suspends through the same attempt-bound guarded stop, so a newer owner session wins. The tool never appears without a compatible helper. One shared broker reservation makes automatic and assistant starts atomic across services; an authorized join is bound to the exact running attempt id, and every terminal or replacement path releases the reservation. A join never falls back to a fresh start, and a new start rechecks the failure window and stored PIN readiness under the admission lock. Connected status never bypasses the portal session check: the active session is verified first, and live answers connected even without a stored PIN. The stored-session check for a connected, recovering or disconnected service runs inside the service worker, serialized with refresh, recovery and queued operations, keeping the generation guard, persistence and scheduling; if it cannot finish safely it gives a fixed refusal. An inconclusive check, including the third within ten minutes, never counts as an expired session for this tool: it returns the fixed check failure and starts no card attempt even when normal session upkeep ends the session as unsettled, while other operations keep their expiry rules. Only a clear logged-out answer lets the card login continue. The stored session is checked before asking for a PIN, a recovering one too; grant and broker-lock checks come first. The call audit opens before any session check, uses one deadline from admission through polling, cancels a queued or running session check when that deadline passes, refuses with the fixed check failure instead of starting a card attempt, finishes the same row on every exit, and records distinct fixed outcomes `connected` and `in_progress` for starter and joiner. Before any connected answer, including after a completed card attempt, it reloads the token and rechecks CanCardLogin against the current connected principal.

Reserve up to three authorized login calls in a rolling 10 minutes per service across tokens, joins included. Use injected Clock and a mutex in the single running router. Over limit give “too many login attempts, wait”. Do not charge status. Audit each admitted call before action, finish before releasing results, audit authenticated refusals as denied. One additional completion row per started attempt. A join returns an independent single-use link. Never expose a raw link payload, contact record, launch secret, ticket in logs or internal owner ID. When a snapshot cannot fit under ResultLimit omit qr_text and retain the page URL and stale-picture warning. login_status rechecks current grant, flag, source and captured attempt after a cancelable wait of up to 50 seconds, returning early on a new comparison code or phase. No disclosure of other attempts. Done need only return state.

```go
// internal/liveqr
type Manager struct { /* private */ }
type Viewer struct { ID, Secret string; Until time.Time }
type View struct { State, Surface, DeviceLink, QRPNG, ControlCode, Nonce string }
func New(clock tara.Clock, broker tara.Broker, db *store.Store, base string) (*Manager, error)
func (m *Manager) Base() string // the canonical direct base origin of issued viewer URLs
func (m *Manager) IssueOwner(service, attemptID string) (string, error)
func (m *Manager) IssueAgent(service, attemptID string, tokenID int64) (string, error)
func (m *Manager) Invalidate(issuedURL string)
func (m *Manager) Redeem(ticket string) (Viewer, error)
func (m *Manager) View(id, secret string) (View, error)
// E22-T2a adds Claim and Submit
func (m *Manager) Claim(id, secret, nonce string) (authn.BrowserLaunch, error)
func (m *Manager) Submit(id, secret, nonce string, result authn.BrowserResult) error
func (m *Manager) Close()
// dashboard, E22-T2b
func (d *Dashboard) ConfigureLiveFrame(origin, path string) error
```

Add Live to router.Options as interface { IssueAgent(string,string,int64) (string,error); Invalidate(string) }. Dashboard.Options.Live and daemon control use *liveqr.Manager. Inject one instance. Base is the first validated dashboard ExtraHosts entry or actual dashboard listener, direct scheme and port, IPv6 bracketed. No inbound Host or forwarded inference. Tickets and viewer secrets each use 32 fresh random bytes, raw base64url, digest storage only. Bind to attempt, offer, source, service, starter, issuer, pinned principal and earlier of attempt end or five minutes. Cap at 1024 total ticket/view entries, 16 per attempt. Clean expired entries on access. Invalidate immediately on end, replacement, disable, revocation, restart or shutdown.

Only exact GET /live/{ticket}, /live/view/{id}/ and /live/view/{id}/status run under security headers, Host, Origin and setup outside admin authentication. No HEAD, encoded aliases, query, prefix bypass or admin authority. Redeem once, set host-only HttpOnly SameSite=Strict cookie scoped to /live/view/{id}/ (Secure under TLS), redirect 303 to clean URL. Reject invalid access uniformly with 404 after outer guards. No storage, referrer, framing, external script, navigation or access logging. Project only state and fresh rendered image or control code to the viewer. Do not serialize internal View as-is.

E22 adds only exact POST /live/view/{id}/claim and /live/view/{id}/result. Require same configured Origin, viewer cookie, per-view CSRF nonce, one live controller and a separate one-use launch challenge. Limit to 16 KiB. Owner-only manual chooser requires admin authorization too. Permit only a configured approved cross-site HTTPS wrapper in viewer frame-src. Validate message origin, source, schema and phase in both directions. No credentials in browser URLs, no arbitrary postMessage target, no SDK on admin origin. Reject integration when an approved isolation site or verified return path is absent.

A failed call returns an MCP tool error (`IsError: true`) whose text is exactly `<code>: <msg>` using section 3. Whether a list is complete is reported by the tool inside `data` (section 7).

### Stored care_team read

Use the existing `call` route with `service:"health"`, `tool:"care_team"`, optional `as` (omitted means self) and closed `args:{before?,limit?}`. This is a separate E13 read permission. All-tools read grants include it. A limited profile grant alone does not. No additional MCP meta-tool, input person field, target selector or freshness flag.

The router recognizes only the compiled CareSource stored-read descriptor. After normal authentication, strict decoding, exact source principal/actor/tool checks and audit admission, run the pure query decoder with no HTTP client. Use the enrolled source principal and its current cached actor evidence, allow enabled disconnected Health, deny disabled, unknown, mismatched, removed or refused actors. Resolve the person's internal registry reference. Read CareHistory and owner fallback in a consistent snapshot, use cached Broker.Status and Broker.Actors only, and project the standard subject/data envelope. Recheck principal, actor and fresh token grants before returning, including any target capability projection. Audit completion before delivery. No Broker.Run, network, switch, login, refresh, writes to care data or notification from this read at any age. The owner's dashboard may read the same stored evidence directly. Strictly isolate all other tool calls on the normal Run path.

```json
{
  "current": {
    "source":"health","gp":{"code":"G1","name":"Example","list":"List A"},
    "practice":{"reg_code":"00000001","name":"Example clinic"},
    "platform":{"code":"","name":"Example platform","host":"patient.example"},
    "valid_from":100,"valid_to":null,"first_seen":100,"last_seen":100,
    "match":"matched","matched_by":"host","plugin_id":"example","enabled":true,"connected":false,
    "granted_tools":[{"name":"conversations","write":false}]
  },
  "last_checked_at":100,"changed_at":null,"stale_hint":false,
  "previous":[],"complete":true
}
```

Times are Unix seconds. Prefer current Health evidence regardless of age. If absent and eligible under §9, use the latest uncleared owner statement with source `owner`, recorded_at, supplied names and host only, no inferred codes, null Health check/change and validity dates, no hint and empty previous. Unknown care yields current, last_checked_at and changed_at null, no guessed route and empty previous. Apply §6 to each route. Return matched_by `host`, `organization_reg_code` or `none`. For a known assignment without a matching plugin return match `unknown`, the fixed message “platform unknown to the broker”, no plugin_id or availability flags and an empty granted_tools list. stale_hint is advisory only. Include previous routes in the same shape, with the historical assignment dates and route first/last seen. Include next_before only when more history exists. Default limit 5, allowed 1–20, positive exclusive cursor, whole records and §7 budget. Keep current on every page.

A source grant permits the matched plugin ID and the two availability booleans alone even without a target grant. Expose no other target identity or status. For each match, compute enabled as state other than disabled and connected as state connected. Map the exact same registry person to the target principal or independently verified represented actor under that target principal. Require a consistent cached principal and actor snapshot. Return sorted names of tools allowed by mayCall on that exact triple, including a write tool only when its own write bit permits it. The list describes effective grants, with connection readiness shown separately. Disabled or never-bound selectors yield no tools. Absent matching authority yields an empty list. A child never inherits the owner's access. Recompute each previous route against the current catalog and grants. Agents make separate, explicitly authorized calls to read a conversation or send a message. The router never forwards a care_team request to the selected portal.

The authenticated dashboard shows “Family doctor changed for <person>” with the most recent changed_at for that actor after a verified GP transition. A first observation, different platform, stale hint or failed check produces no such notice.

## 12. Configuration

```go
// package daemon
type Config struct {
	StateDir      string // default: $XDG_STATE_HOME/tara-brokerd, else ~/.local/state/tara-brokerd
	MCPAddr       string // default "127.0.0.1:8787"
	DashboardAddr string // default "127.0.0.1:8788"
	// Hosts the dashboard and the MCP endpoint answer to, as they appear in the
	// Host header, in addition to the listen addresses and "localhost:<port>".
	// Example: "box.tailnet.ts.net:8788".
	ExtraHosts []string
	AutoUpdate bool
	Version string
	CardHelper string
	CardServices []string
}

type Info struct {
	MCPURL       string
	DashboardURL string
}

// Run blocks until ctx ends. ready is called once, after both listeners are open.
func Run(ctx context.Context, cfg Config, ready func(Info)) error
```

The dashboard takes these options:

```go
// package dashboard
type Options struct {
	Services []service.Provider
	Update func() UpdateStatus
	Live *liveqr.Manager
	Broker tara.Broker
	Store  *store.Store
	Clock  tara.Clock
	Hosts  []string // Host header values the dashboard answers to
	MCPURL string   // the address agents connect to, as daemon.Info reports it; "" is allowed
	Logger *slog.Logger
}
```

A listen address must be a loopback IP address or a Tailscale address (`100.64.0.0/10`, `fd7a:115c:a1e0::/48`). Anything else — an empty host, a host name, `0.0.0.0`, `::`, a LAN or public address — is rejected at start: the daemon has no TLS.

Flags of `tara-brokerd run`: `--state-dir`, `--mcp-addr`, `--dashboard-addr`, `--extra-host` (repeatable), `--log-level`. Environment variables with the same meaning: `TARA_BROKERD_STATE_DIR`, `TARA_BROKERD_MCP_ADDR`, `TARA_BROKERD_DASHBOARD_ADDR`, `TARA_BROKERD_EXTRA_HOSTS` (comma-separated). A flag overrides the variable.

E17 adds -card-helper (default sibling tara-cardsign) and -card-services (comma separated, TARA_BROKERD_CARD_SERVICES). Missing helper or unapproved method hides card. The helper protocol is version 1. See E17 for command, timeout, lock, release and recovery requirements.

## 13. Audit action words (task 046)

The audit row has an `action` column, added by schema v15 as `action TEXT NOT NULL DEFAULT ''`. `store.AuditRow` carries `Action string` when read. `AuditBegin` always opens a row with an empty action, `AuditFinish` never changes it, and `AuditEvent` leaves it empty; existing rows and actor references keep their values and read with an empty action. The separate optional step is `func (s *Store) AuditAction(id int64, action string) error`: it stores one fixed word on a row that is still pending, rejects a missing, overlong or malformed word and returns `ErrNotFound` for a finished or unknown row. A word is 1 to 32 lower-case ASCII letters, with single underscores between parts. The store checks only that syntax; it cannot tell a fixed word from lower-case free text such as `hello`. The router must pass only a word from the tool's fixed declaration or its own `preview` constant, never arguments, texts, codes, ids or confirmation ids.

A tool declares the small fixed set of action words it may record in `service.Tool.Actions`. The words for the new writes are `preview`, `ban`, `lift`, `agree`, `refuse`, `inquiry`, `reply`, `plan` and `withdraw`; the Rahvastikuregister `person` tool declares the fixed marker `child` for a successful child read. Declarations are lower-case fixed words without duplicates. A non-confirmed write tool cannot declare actions, because its word could not be made durable before the mutation. A handler chooses one declared word by setting `tara.Op.Action`; the router checks the exact word against the declaration and records only that word.

A refused request, invalid arguments, a denied grant, a failed handler check or a rejected confirmation records no action. For a confirmed tool, the audit row is opened without an action. A successful preview or choices call records `preview`. When dispatch is allowed, after the confirmation and every router and handler check have passed and before the first `Dispatch`, the router validates the chosen write word and calls `AuditAction` on the pending row. A missing or undeclared word, or a failure to store it, prevents the dispatch and nothing is sent. Thus an interrupted or unknown delivery already shows the chosen word, while a refused confirmation claims no action. For a non-confirmed read such as `person`, a declared marker is stored only when the handler returns success and the answer passes encoding; a refused child lookup claims no read, and reading the owner's own record carries no marker. The audit shows the action beside the tool; the word is the only thing recorded from the action mechanism.

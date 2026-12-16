# Contracts

Every name that more than one package uses is defined here. Tasks refer to this file by section number. If a task and this file disagree, this file wins and the disagreement goes to `QUESTIONS.md`.

What the declarations mean for a service plugin — who calls what, when, and what each side promises — is in `docs/service-contract.md`.

## 1. Module, packages, dependencies

Module `github.com/EmpiresHQ/tara-broker`, Go 1.26.0. Declarations below take effect at the introducing task. Preserve existing behavior until its cutover. No automatic registration, new dependency or change to a shared signature outside the specified rows.

| Directory | Package | May import, in non-test files (inside this module) |
| --- | --- | --- |
| `store/` | `store` | none |
| `authn/` | `authn` | none |
| `authn/authntest/` | `authntest` | `authn` |
| `providers/**` | provider | `authn` |
| `tara/` | `tara` | `store`, `authn`, `internal/loginqr` |
| `tara/taratest/` | `taratest` | `tara`, `service`, `authn`, `store`, `testutil/fakeportal` |
| `service/` | `service` | `tara`, `authn` |
| `services/**` | portal | `tara`, `service`, `authn`, reviewed `providers/{govsso,direct,dokobit}` |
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
| `skills/` | `skills` | none |
| `agents/` | `agents` | `skills` |

Until E18-T8 keep the three existing daemon imports. Test files may additionally use `testutil/writecheck`, `tara/taratest`, `testutil/fakeportal`, `authn/authntest`, `authn`, `store`, `service` and the MCP SDK. Core and edge integration tests may import existing fixture portals and `providers/govsso`. Portal tests never import sibling portals. Allow tara/taratest to use testutil/fakeportal. No production dependencies on test helpers. No MVP imports.

Review all in-process Go. Provider and portal production files may use pure data, encoding, URL, text, validation, context and time types. For `net/http` allow Header, Status* and Method* selectors only. Reject dot/blank imports, disguised selectors, raw networking, filesystem, environment, unsafe, cgo, exec, logging, escape directives, goroutines, init, mutable caches and real-time waits, including build-tagged files. Allow existing immutable declaration tables and compiled regexes. Only the helper uses scard.

`scripts/check-imports.sh` enforces this table.

Third-party modules, exact versions:

| Module | Version | Used by |
| --- | --- | --- |
| `modernc.org/sqlite` | v1.64.0 | `store` |
| `github.com/modelcontextprotocol/go-sdk` | v1.9.1 | `router` |
| `github.com/skip2/go-qrcode` | v0.0.0-20200617195104-da1b6568686e | `internal/loginqr`, legacy `dashboard` and `cmd/tara-brokerd` during migration |
| `github.com/ebfe/scard` | v0.0.0-20241214075232-7af069cabc25 | `cmd/tara-cardsign` (E17) |
| `golang.org/x/term` | v0.49.0 | `cmd/tara-brokerd` (reading a password without echo) |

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

## 5. HTTP to a portal

A service declares every endpoint it will ever call.

```go
// package tara
type Endpoint struct {
	Name          string   // unique within the service, e.g. "prescriptions"
	Method        string   // "GET", "PUT" or "POST"
	Path          string   // "/api/health-history/{id}": {name} is one path segment
	Query         []string // names of the query parameters that may be sent
	AgentReadable bool     // may be requested from inside a tool handler
	StateChanging bool
	AgentWriteTool string
	OnlyTool string
	ValidateBody func([]byte) error
	SendOrigin bool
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

**Declaration rules** (`ValidateService`): the origin parses and has no path, query or fragment; its scheme is `https` (or `http` when `allowInsecureHTTP`, tests only); endpoint names are unique and non-empty; methods are `GET`, `PUT` or `POST`; every path starts with `/`; every `{name}` is a whole segment and names are unique within a path; an endpoint is never both `AgentReadable` and `StateChanging`.

```go
// tara
type Authority struct { Agent bool; ToolName string; Write bool }
func CheckAuthorized(endpoints []Endpoint, a Authority, req Request) (Endpoint, string, error)
// tara/taratest
func NewToolClient(def tara.Service, name string, write bool) *FakeClient
```

Preserve CheckRequest and NewFakeClient as unnamed compatibility calls. Derive Authority only from the actual selected tool after Authorize. AgentWriteTool requires StateChanging, forbids AgentReadable and names one declared write tool. OnlyTool narrows AgentReadable to one declared tool. The labelled E11 fine effect is the sole read-grant acknowledgement. Service-mode clients cannot call named mutations. No implicit access to refresh, switch or authentication endpoints. Shared POST paths require separate operation names and exact typed validators on every variant. Validate a frozen body before sending. A validator error maps to bad_request with a fixed message.

Permit Accept, Content-Type and the verified health subject header only. Reject credentials, hop-by-hop fields, case aliases, duplicates, unsafe encodings, traversal and user-selected Origin. SendOrigin derives Origin from the exact declared portal. Cap request and response headers at 32 KiB each, 64 requests per operation and 8 MiB per decoded data response including errors. Strip Set-Cookie and token headers from responses after jar processing. No redirect, implicit mutation retry or reuse beyond the operation.

**Request rules** (`CheckRequest`), checked in this order; each violation is `Errf(CodeBadRequest, <message>)` and nothing is sent:

| # | Rule | Message |
| --- | --- | --- |
| 1 | `req.Endpoint` names a declared endpoint | `undeclared endpoint` |
| 2 | authority permits the named read, write or service operation | `endpoint not available to tools` |
| 3 | `PathArgs` has exactly the keys named in `Path`; each value is non-empty and is not `.` or `..` | `path arguments do not match` |
| 4 | every key of `Query` is listed in `Endpoint.Query` | `query parameter not declared` |
| 5 | no key of `Query` has more than one value | `query parameter repeated` |

The URL is `service.Origin()` + path, where each `{name}` is replaced by `url.PathEscape(value)`.

**What `Client.Do` returns.** Redirects are never followed: a 3xx is `Errf(CodeUpstream, "unexpected redirect")`. A network error is an error for which both `CodeOf(err) == CodeUpstream` and `errors.Is(err, ErrTransport)` hold. A body larger than 8 MiB is `Errf(CodeUpstream, "response too large")`. Any other HTTP status, including 4xx and 5xx, is **not** an error: the caller reads `Response.Status`.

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
    Login   LoginPlan
    Session SessionPolicy
    Cookies []CookieRule
}
type CookieRule struct {
    Name, Path string                // exact name, permitted cookie path
    Domain string                    // empty means the portal host only
    Required bool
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

Renew requires Refresher and positive Margin. Schedule at max(now+RetryMin, expiry−Margin), bounded by the effective limit. Probe uses positive Every with Liveness only. Passive has no maintenance. Never advance success time on no progress. Clamp to earliest reported time (or positive Estimate for zero), binding and portal caps measured from the original auth anchor. Preserve deadlines and back off on failure. Expiry has priority. No estimate exhaustion or transient error authorizes automatic card use. Health and eesti use Renew with 5 min margin and GovSSO 12 h cap. SMIT fines probes every 9 min with a 14 min estimate. Native portals need separate evidence. Require exact issuer and cookie scope throughout receipt, promotion, rotation and restart. Limit jars to 64 cookies of 4096 bytes each. Preserve mandatory paths, Secure and prefix rules.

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
type Route struct { Key, Method, Path string }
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
```

Use provider IDs govsso, direct and dokobit. Stable binding keys govsso, smit, native and dokobit-embedded. Offers intersect provider, binding, configuration, source and verified evidence. No implicit capability. A chooser is widget-only and lists its real methods. Smart-ID QR accepts none with qr-link or qr-png. Classic uses personal-code and compare. Mobile-ID uses phone-and-code and compare. A widget or redirect may own input and comparison for a verified method. Local card requires none, none, LocalCard and explicit opt-in. StoredPush is true only for verified one-shot classic/Mobile-ID with broker-managed inputs. No TARA classic. Browser-only manual entry never advertises stored push. A widget card has no access to the helper.

Prepare, Run, Finalize and completePortal run once in order on one attempt jar. PortalIO.JSON accepts declared same-origin keys, nil input for no body and typed output. Provider Request is restricted by key, method, path and exact HTTPS origin including port. URL is for an approved start, query or redirect only. Limit redirects to 20 GET hops. Reject userinfo, reposts and wrong landing. Upgrade the existing measured fines HTTP landing before transport. Only the test override permits loopback HTTP. Keep the 30 s per-request and five-minute attempt deadlines. Limit decoded HTML to 1 MiB, small authentication JSON to 64 KiB, frame JSON to 256 KiB and PNG to 128 KiB and 1024×1024 pixels. Reject other image types. Retire prompts on stage change or FrameUntil.

Landed requires verified actual portal landing. SessionInJar carries no payload. ReturnToken requires a single opaque token. RedirectResult also requires verified state. No proof is a published session. Confirm portal identity and time before guarded save. Keep challenge, token, QR and input material exclusively in the selected attempt except the protected owner record. No contact fields in status, grants, audit, logs, socket, MCP or URLs. A plugin only receives inputs required by the selected protocol. Browser launches use a separately approved integration site. The daemon never executes the SDK or calls a guessed endpoint.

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
	Write bool
	Effect string // empty except "acknowledges receipt" on fines.fine
}

type Handler func(ctx context.Context, op *tara.Op, args json.RawMessage) (any, error)

type Provider interface {
	tara.Service
	Tools() []Tool
}

// DecodeArgs decodes args into v and rejects unknown fields.
// Empty or null args decode as an empty object.
func DecodeArgs(args json.RawMessage, v any) error // returns *tara.Error with CodeBadRequest
```

```go
// package tara
type Op struct {
	Client    Client // agent mode
	Subject   Actor  // verified: the portal resolves the session to this identity
	Principal Actor
	Now       time.Time
}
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

A confirmed write returns a Delivery value. Partial means an accepted first send with a failed or uncertain second step. Preserve the receipt and audit partial. A known refusal yields a safe fixed error. A lost or ambiguous first result yields CodeDeliveryUnknown with “delivery unknown, check the conversation before sending again”. No portal, transport, core, agent guidance or test may prescribe automatic resend. Finish audits the outcome before releasing results. Requests never include actor overrides, attachments or user-controlled routes. No message subject, text, receipt or response payload enters audit. CheckProvider exercises each write with a named fake client, denied sibling, exact route and secret markers.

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

```go
// daemon
func ControlSocketPath(stateDir string) string

// package service
func FindTool(tools []Tool, name string) (Tool, bool)

// package tara
func (st Status) PrincipalID() string // the principal's id, "" when unknown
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
	CardEligible bool
	CardStop string
	Service     string
	Title       string
	State       State
	Reason      string // for not_connected: "never", "expired", "unreadable"; else ""
	Principal   *Actor // nil when unknown
	ExpiresAt   time.Time
	RefreshedAt time.Time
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
)
type LoginOptions struct {
    Binding string
    Method LoginMethod
    Phone, IDCode string            // compatibility with internal owner fixtures only
    Source LoginSource
    TokenID int64                   // agent only
    ExpectedPrincipal string        // from trusted state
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

E19-T1 introduces selection, status, view and CancelAttempt. T3c adds the browser methods. Keep CancelLogin for trusted legacy callers. E16-T3c enables Agent. E17 enables AutomaticCard. E20 adds expiry basis and hook metadata. E17 adds card options and status. Update FakeBroker with each Broker change. Snapshot values are comparable, copy Status.Offers deeply. Never serialize LoginView wholesale. Preserve pending, verifying, done, failed and empty. A new stage advances Revision. A stale ID cannot cancel, claim or finish a replacement.

BeginLogin defaults to Owner. Only a trusted router supplies Agent, TokenID and ExpectedPrincipal. Before admitting, joining and publishing recheck the last enrolled principal, enabled service, offer and live authorization. An agent joins only a matching agent attempt, never replaces one. Compare starter and expected identity under the publication guard before saving. Wrong person fails with “the login was confirmed by a different person”. A child grant grants no self data. Owner may enroll a new principal. Old grants then stop matching.

POST /v1/login/{service} accepts only method and optional binding from E19-T7. Reject phone and id_code. Keep existing service metadata, add offers. Events carry attempt_id, binding, provider, method, state, surface, revision, deadline, frame_until, device_link or qr_png or control_code, code and safe error. Omit empty fields. Browser-required owner events may carry browser_required and browser_url once. NDJSON lines at most 256 KiB. Use attempt_id for DELETE and scoped events. Never stream raw browser launches or credentials. CLI flags -binding and -method are optional, -mobile-id remains an alias. Push input comes from the store. A selector-only request resolves only an unambiguous supported method.

E17 grants Runtime.CardProof exactly once to a selected local card offer on an opted-in service with a ready helper. Pin origin to TARA base or the reviewed native origin. Check cancellation, deadline and generation before dispatch. Never accept a caller-selected digest. Observe the helper protocol, exclusive transaction, durable lock and 3/3 guard in E17. Only owner or eligible automatic source may invoke it.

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
-- v4, E19-T3a
CREATE TABLE owner_contact (
    id INTEGER PRIMARY KEY CHECK(id=1),
    personal_code TEXT NOT NULL DEFAULT '',
    phone TEXT NOT NULL DEFAULT '',
    revision INTEGER NOT NULL DEFAULT 0
);
INSERT INTO owner_contact(id) VALUES(1);
-- v5, E16-T3a
ALTER TABLE tokens ADD COLUMN may_login INTEGER NOT NULL DEFAULT 0 CHECK(may_login IN (0,1));
-- v6, E20-T1
ALTER TABLE sessions ADD COLUMN binding TEXT;
ALTER TABLE sessions ADD COLUMN auth_at INTEGER;
-- v7, E17-T3b
ALTER TABLE services ADD COLUMN card_owner TEXT NOT NULL DEFAULT '';
ALTER TABLE services ADD COLUMN card_state TEXT NOT NULL DEFAULT 'off'
    CHECK(card_state IN ('off','enrolled','eligible','suspended'));
ALTER TABLE services ADD COLUMN card_stop TEXT NOT NULL DEFAULT '';
```

```go
// store, add MayLogin bool to Token, Binding string and AuthAt int64 to Session.
// Existing E10/E13 Grant.Write and Grant.Tools []ToolAccess stay in force.
type OwnerContact struct { IDCode, Phone string; Revision int64 }
func (s *Store) OwnerContact() (OwnerContact, error)
func (s *Store) SaveOwnerContact(c OwnerContact, at int64) error
func (s *Store) ClearOwnerContact(revision, at int64) error
type Access struct { Grants []Grant; MayLogin bool }
func (s *Store) CreateTokenWithAccess(label string, hash []byte, a Access, at int64, audit *AuditRow) (Token, error)
func (s *Store) ReplaceAccess(id int64, a Access, at int64, audit *AuditRow) error
func (s *Store) CanLogin(id int64, service, principal string) (bool, error)
func (s *Store) SaveAgentLogin(p Principal, sess Session, tokenID, contactRevision int64) error
func (s *Store) UpdateSessionState(row Session) error
type CardState struct { Owner, State, Stop string }
func (s *Store) CardState(service string) (CardState, error)
func (s *Store) SetCardState(service string, state CardState) error
func (s *Store) SaveCardLogin(p Principal, sess Session, automatic bool) error
```

One owner per private state dir (0700), database and sidecars owner-only (0600). Admin GET /login-details shows a constant mask or unset, POST requires admin session, Origin and CSRF. Accept save or clear, revision and on save id_code (11 ASCII digits) and optional phone (E.164, plus then 8–15 digits, nonzero first digit). Save replaces both fields. Clear erases both and keeps an advancing revision. Require configured admin, expected revision and fixed admin event login-details-save or login-details-clear in one transaction. No GET values, redisplay, installer field or new credential export. Never log the struct. Use inputs only for their declared private authentication request. Recheck revision before push and publication. Existing identity and grant keys come from portal proof, never from these fields.

MayLogin defaults false. Preserve CreateToken default and ReplaceGrants flag in the same transaction. Access changes include all grants, tool limits and audit. Tools nil means every tool, non-nil empty is invalid. Limited Write is aggregate only. CanLogin requires an unrevoked token with flag and matching principal grant on an enabled service. Guarded SaveAgentLogin repeats it inside the write transaction plus proposed owner and contact revision (zero only for a non-push). The new session and principal commit together. Never substitute the joiner for the starter.

UpdateSessionState updates exactly one existing session including cookies, expiry, refreshed_at and unsettled_since, preserving original creation, binding and authentication time. Legacy null binding requires a single known historic route. For capped legacy sessions use created_at less LoginTimeout. No clock reset during recovery. Keep dirty state until commit.

An opted-in owner login enrolls the verified card_owner. A confirmed expiry or proven hard cap changes enrolled to eligible atomically with session removal. Manual cancellation or incompatible owner suspends, disable clears card state together with the session. Re-enabling never enrolls. SaveCardLogin checks enabled, owner and eligibility for automatic attempts in the save transaction. Persist stop reasons as fixed codes. No PIN in SQLite. E17 uses private card.pin and durable card.lock separately.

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

## 10. Tokens and passwords

- Agent token: the string `tb_` followed by 32 random bytes from `crypto/rand`, encoded with `base64.RawURLEncoding` (43 characters, 46 in total). Stored as `sha256.Sum256([]byte(token))`. Shown to the owner once. Both the router and the dashboard need these, so they live in package `tara`:
  ```go
  func NewAgentToken() (token string, hash []byte, err error)
  func HashAgentToken(token string) []byte
  ```
- Admin password hash (functions `dashboard.HashPassword` and `dashboard.CheckPassword`): PBKDF2-HMAC-SHA256 from the standard library package `crypto/pbkdf2`, 600000 iterations, 16-byte random salt, 32-byte key. Stored as the string `pbkdf2-sha256$600000$<salt base64 raw std>$<key base64 raw std>`. Compared with `subtle.ConstantTimeCompare`.

## 11. MCP surface

One stateless endpoint `/mcp`. The three base tools remain. Add both login tools only for a freshly resolved MayLogin token with Live configured.

| Tool | Arguments | Result |
| --- | --- | --- |
| `list_services` | none | `{"services":[{"name","title","state","actors":[{"id","name","relation"}]}]}` — only services and actors the token is granted |
| `describe_service` | `service` (string, required) | `{"name","title","tools":[{"name","description","input_schema","output_schema"}]}`; `output_schema` is omitted when the tool has none |
| `call` | `service` (string, required), `tool` (string, required), `args` (object, optional), `as` (string, optional: an actor id) | `{"subject":{"id","name"},"data":<tool result>}` |
| `login` | service required, binding and method optional | state, surface, optional url, qr_text, control_code, note and next |
| `login_status` | service required | state, optional fresh qr_text, control_code or fixed error |

Use two immutable MCP server variants, selected in the request factory. Add permitted offers to list_services for eligible callers and write and optional effect to describe_service. Preserve E13 visibility. Strictly reject all caller-supplied login inputs, unknown/duplicate keys, card, ungranted, disabled, missing principal and unsupported selection. Default QR only. Already connected yields no URL. Use CanLogin for starter and viewer on access, require the stored personal code to match the pinned person for a direct push. Agent login may itself send a supported stored push. No extra owner action before the phone prompt. A 4-digit control_code is a comparison value distinct from contact fields.

Reserve up to three authorized login calls in a rolling 10 minutes per service across tokens, joins included. Use injected Clock and a mutex in the single running router. Over limit give “too many login attempts, wait”. Do not charge status. Audit each admitted call before action, finish before releasing results, audit authenticated refusals as denied. One additional completion row per started attempt. A join returns an independent single-use link. Never expose a raw link payload, contact record, launch secret, ticket in logs or internal owner ID. When a snapshot cannot fit under ResultLimit omit qr_text and retain the page URL and stale-picture warning. login_status rechecks current grant, flag, source and captured attempt after a cancelable wait of up to 50 seconds, returning early on a new comparison code or phase. No disclosure of other attempts. Done need only return state.

```go
// internal/liveqr
type Manager struct { /* private */ }
type Viewer struct { ID, Secret string; Until time.Time }
type View struct { State, Surface, DeviceLink, QRPNG, ControlCode, Nonce string }
func New(clock tara.Clock, broker tara.Broker, db *store.Store, base string) (*Manager, error)
func (m *Manager) IssueOwner(service, attemptID string) (string, error)
func (m *Manager) IssueAgent(service, attemptID string, tokenID int64) (string, error)
func (m *Manager) Invalidate(issuedURL string)
func (m *Manager) Redeem(ticket string) (Viewer, error)
func (m *Manager) View(id, secret string) (View, error)
// E22-T2a adds Claim and Submit
func (m *Manager) Claim(id, secret, nonce string) (authn.BrowserLaunch, error)
func (m *Manager) Submit(id, secret, nonce string, result authn.BrowserResult) error
func (m *Manager) Close()
```

Add Live to router.Options as interface { IssueAgent(string,string,int64) (string,error); Invalidate(string) }. Dashboard.Options.Live and daemon control use *liveqr.Manager. Inject one instance. Base is the first validated dashboard ExtraHosts entry or actual dashboard listener, direct scheme and port, IPv6 bracketed. No inbound Host or forwarded inference. Tickets and viewer secrets each use 32 fresh random bytes, raw base64url, digest storage only. Bind to attempt, offer, source, service, starter, issuer, pinned principal and earlier of attempt end or five minutes. Cap at 1024 total ticket/view entries, 16 per attempt. Clean expired entries on access. Invalidate immediately on end, replacement, disable, revocation, restart or shutdown.

Only exact GET /live/{ticket}, /live/view/{id}/ and /live/view/{id}/status run under security headers, Host, Origin and setup outside admin authentication. No HEAD, encoded aliases, query, prefix bypass or admin authority. Redeem once, set host-only HttpOnly SameSite=Strict cookie scoped to /live/view/{id}/ (Secure under TLS), redirect 303 to clean URL. Reject invalid access uniformly with 404 after outer guards. No storage, referrer, framing, external script, navigation or access logging. Project only state and fresh rendered image or control code to the viewer. Do not serialize internal View as-is.

E22 adds only exact POST /live/view/{id}/claim and /live/view/{id}/result. Require same configured Origin, viewer cookie, per-view CSRF nonce, one live controller and a separate one-use launch challenge. Limit to 16 KiB. Owner-only manual chooser requires admin authorization too. Permit only a configured approved cross-site HTTPS wrapper in viewer frame-src. Validate message origin, source, schema and phase in both directions. No credentials in browser URLs, no arbitrary postMessage target, no SDK on admin origin. Reject integration when an approved isolation site or verified return path is absent.

A failed call returns an MCP tool error (`IsError: true`) whose text is exactly `<code>: <msg>` using section 3. Whether a list is complete is reported by the tool inside `data` (section 7).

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

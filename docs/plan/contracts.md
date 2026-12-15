# Contracts

Every name that more than one package uses is defined here. Tasks refer to this file by section number. If a task and this file disagree, this file wins and the disagreement goes to `QUESTIONS.md`.

What the declarations mean for a service plugin — who calls what, when, and what each side promises — is in `docs/service-contract.md`.

## 1. Module, packages, dependencies

Module path: `github.com/EmpiresHQ/tara-broker`. The `go` line in `go.mod` is `1.26.0` or whatever higher version `go get` writes for the pinned modules.

| Directory | Package | May import, in non-test files (inside this module) |
| --- | --- | --- |
| `store/` | `store` | none |
| `tara/` | `tara` | `store` |
| `tara/taratest/` | `taratest` | `tara`, `service` |
| `service/` | `service` | `tara` |
| `services/health/` | `health` | `tara`, `service` |
| `services/fines/` | `fines` | `tara`, `service` |
| `services/eesti/` | `eesti` | `tara`, `service` |
| `update/` | `update` | `tara` (E15: finding, verifying and installing a release) |
| `router/` | `router` | `tara`, `service`, `store` |
| `dashboard/` | `dashboard` | `tara`, `store`, `service` (E13: the tools of a service for the grant form) |
| `daemon/` | `daemon` | all of the above except `taratest` |
| `cmd/tara-brokerd/` | `main` | `daemon`, `store`, `dashboard` (only for `HashPassword`), `tara` (only for `RealClock`), `agents`, `update` (E15: the update command) |
| `cmd/tara-cardsign/` | `main` | none (E17: the ID card helper, Linux and cgo only) |
| `testutil/fakeportal/` | `fakeportal` | none |
| `skills/` | `skills` | none |
| `agents/` | `agents` | `skills` |

Test files (`*_test.go`) may additionally import `tara/taratest`, `testutil/fakeportal`, `store`, `service`, `services/health`, `services/fines`, `services/eesti` and the MCP SDK. No file ever imports `mvp/`.

`scripts/check-imports.sh` enforces this table.

Third-party modules, exact versions:

| Module | Version | Used by |
| --- | --- | --- |
| `modernc.org/sqlite` | v1.64.0 | `store` |
| `github.com/modelcontextprotocol/go-sdk` | v1.9.1 | `router` |
| `github.com/skip2/go-qrcode` | already in `go.mod` | `dashboard`, `cmd/tara-brokerd` (E16: the QR in the terminal) |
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
	StateChanging bool     // true for refresh and identity switch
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

**Request rules** (`CheckRequest`), checked in this order; each violation is `Errf(CodeBadRequest, <message>)` and nothing is sent:

| # | Rule | Message |
| --- | --- | --- |
| 1 | `req.Endpoint` names a declared endpoint | `undeclared endpoint` |
| 2 | in agent mode the endpoint is `AgentReadable` | `endpoint not available to tools` |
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

	// LoginStart is the URL whose redirect chain ends on TARA's login page.
	LoginStart() string
	// LoginHosts are host names the login chain may pass through, in addition
	// to the service origin and the core's TARA and GovSSO hosts.
	LoginHosts() []string

	// CompleteLogin runs after the redirect chain has returned to the service.
	// It proves the session is authenticated and reports who logged in and
	// until when the session is valid.
	CompleteLogin(ctx context.Context, c Client) (principal Actor, expiresAt time.Time, err error)

	// Refresh extends the session and returns the new, verified expiry.
	Refresh(ctx context.Context, c Client) (expiresAt time.Time, err error)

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

The `Client` passed to these methods is in **service mode**: it may call every declared endpoint.

## 7. Tools

```go
// package service
type Tool struct {
	Name         string          // "prescriptions"
	Description  string          // one or two sentences for the agent
	InputSchema  json.RawMessage // JSON Schema, type "object", "additionalProperties": false
	OutputSchema json.RawMessage // JSON Schema of the result; may be nil
	Handler      Handler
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
```

A handler returns a value that `encoding/json` can marshal. It never returns a portal body as a string.

A tool that returns a list uses this envelope and accepts an optional integer argument `offset` (default 0):

```json
{"items": [...], "total": 37, "offset": 0, "complete": false, "next_offset": 12}
```

`total` is the number of items the portal returned; `items` starts at `offset` and holds as many whole items as fit under the size limit; `complete` is true when `offset + len(items) == total`; `next_offset` is present only when `complete` is false.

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

type LoginMethod string

const (
	LoginSmartIDQR LoginMethod = "smartid-qr"
	LoginMobileID  LoginMethod = "mobile-id"
)

type LoginOptions struct {
	Method LoginMethod
	Phone  string // mobile-id only, e.g. "+3725xxxxxxx"
	IDCode string // mobile-id only
}

type LoginView struct {
	AttemptID   string
	Method      LoginMethod
	State       string // "pending", "verifying", "done", "failed", or "" when there is no attempt
	DeviceLink  string // smartid-qr: the current link to render as a QR code
	ControlCode string // mobile-id: the 4 digits to compare on the phone
	Error       string // a short message written by us
}
```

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

The only foreign key is `grants.token_id`. A grant for the principal itself is a row whose `actor_id` equals `principal_id`.

```go
// package store
type Cookie struct {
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

The full `store` API is in E2.

## 10. Tokens and passwords

- Agent token: the string `tb_` followed by 32 random bytes from `crypto/rand`, encoded with `base64.RawURLEncoding` (43 characters, 46 in total). Stored as `sha256.Sum256([]byte(token))`. Shown to the owner once. Both the router and the dashboard need these, so they live in package `tara`:
  ```go
  func NewAgentToken() (token string, hash []byte, err error)
  func HashAgentToken(token string) []byte
  ```
- Admin password hash (functions `dashboard.HashPassword` and `dashboard.CheckPassword`): PBKDF2-HMAC-SHA256 from the standard library package `crypto/pbkdf2`, 600000 iterations, 16-byte random salt, 32-byte key. Stored as the string `pbkdf2-sha256$600000$<salt base64 raw std>$<key base64 raw std>`. Compared with `subtle.ConstantTimeCompare`.

## 11. MCP surface

One endpoint, path `/mcp`, three tools. Names and argument names are fixed:

| Tool | Arguments | Result |
| --- | --- | --- |
| `list_services` | none | `{"services":[{"name","title","state","actors":[{"id","name","relation"}]}]}` — only services and actors the token is granted |
| `describe_service` | `service` (string, required) | `{"name","title","tools":[{"name","description","input_schema","output_schema"}]}`; `output_schema` is omitted when the tool has none |
| `call` | `service` (string, required), `tool` (string, required), `args` (object, optional), `as` (string, optional: an actor id) | `{"subject":{"id","name"},"data":<tool result>}` |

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

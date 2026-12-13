# E3. Core

**Executor: CODER.** Package `tara` and the fake portal it is tested against. Twenty small tasks, done strictly in order. Read contracts sections 2 to 8 and `docs/service-contract.md` first.

EM-T1 and EM-T2 (in `EM-mocks.md`) are done right after E3-T1; E3-T6 needs EM-T2.

No test in this epic touches the network: the fake portal is reached through its own in-memory transport.

## How the core is built (read before every task)

These unexported types are fixed. E3-T7 declares all of them; later tasks add behaviour, not fields.

```go
type Core struct {
	opts          Options
	clock         Clock
	svcs          map[string]*svc
	order         []string           // service names in Options.Services order
	workCtx       context.Context    // cancelled when the shutdown grace is over
	cancelWork    context.CancelFunc
	wg            sync.WaitGroup     // workers and login goroutines
	closeOnce     sync.Once
	switchTimeout time.Duration      // SwitchTimeout; tests shorten it
	shutdownGrace time.Duration      // ShutdownGrace; tests shorten it
}

type svc struct {
	def   Service
	ident IdentityService // nil when def does not implement it

	mu        sync.Mutex // the state mutex: guards every field below
	gen       uint64     // moves whenever sess is replaced or removed
	state     State
	reason    string
	sess      *session   // non-nil only in StateConnected and StateRecovering
	principal *Actor
	lastErr   Code
	login     *loginAttempt
	closing   bool       // Close was called: admit nothing

	pending []*job // waiting agent operations, oldest first, at most QueueSize
	running *job

	needRecover     bool         // a liveness check of a restored session is due
	needDiscover    bool         // the actor list should be re-read
	discoverWaiters []chan error // Rediscover callers; each channel has capacity 1

	refreshRetryAt time.Time     // zero: no retry pending
	refreshBackoff time.Duration // last delay used
	recoverRetryAt time.Time
	recoverBackoff time.Duration

	// What is in memory but not yet in the store. Memory is always changed
	// first; a failed write leaves the flag set and is retried.
	expiryDirty    bool
	cookiesDirty   bool
	unsettledDirty bool
	persistRetryAt time.Time

	wake chan struct{} // capacity 1
}

type session struct {
	gen            uint64
	jar            *Jar
	httpc          *http.Client
	userAgent      string
	expiresAt      time.Time
	refreshedAt    time.Time
	nextRefreshAt  time.Time // when the worker refreshes next; set by setExpiry
	unsettledSince time.Time // zero when not flagged
}

type job struct {
	ctx     context.Context // the caller's
	gen     uint64
	actorID string
	hooks   RunHooks
	fn      func(ctx context.Context, op *Op) (any, error)
	done    chan jobResult // capacity 1
	// abandoned is set under svc.mu when the caller stopped waiting for a running job.
	abandoned bool
}

type jobResult struct {
	result  any
	subject Actor
	err     error
	// rejected: the job was failed while it was still in pending. Nobody has
	// called a hook for it; Run calls hooks.Reject.
	rejected bool
}

// The worker's possible actions, in the priority order of E3-T14.
type action int
const (
	actWait action = iota
	actExit
	actRecover
	actPersist
	actRefresh
	actDiscover
	actJob
)

type loginAttempt struct {
	id     string // 16 random bytes, hex
	gen    uint64 // svc.gen when the attempt began
	cancel context.CancelFunc
	view   LoginView
}
```

These declarations are complete: no task adds a field or an action. A field that a task does not use yet simply stays at its zero value.

One helper is used wherever pending jobs are failed (disable, expiry, shutdown):
```go
// failPending empties s.pending, giving every job jobResult{err: err, rejected: true}.
// Call it with s.mu held. It never blocks: done has capacity 1 and is written once.
func (s *svc) failPending(err error)
```

**Nine rules. Every task obeys all of them.**

1. **One worker goroutine per service** does everything that touches that service's session: operations, refresh, recovery, discovery. Requests of one session never overlap. The only other goroutine that talks to a portal is a login attempt, and it uses its own jar and client.
2. **`svc.mu` guards state, nothing else.** Never hold it during network I/O, while calling a plugin method, a hook, or `fn`.
3. **Nothing blocks under `svc.mu`.** No channel send or receive that can wait, no `Clock.After`, no `Wait`.
4. **Publishing goes through `publish`.** `func (s *svc) publish(gen uint64, fn func() error) (ran bool, err error)` locks `s.mu` itself, compares `gen` with `s.gen`, and only if they are equal runs `fn` and returns its error. `fn` runs with the mutex held: it must not lock `s.mu` again and must not call `publish`. It may write to the store and change `s`'s fields. A stale generation returns `false, nil` and changes nothing.
5. **Waking the worker never blocks:** `select { case s.wake <- struct{}{}: default: }`. The worker never sends work to itself through a channel; it sets a flag (`needRecover`, `needDiscover`, a retry time) and loops.
6. **The worker re-reads state on every pass.** After anything that took time, it takes `s.mu` again and checks `gen` and `state` before acting on what it learned.
7. **Text from a portal never leaves the plugin.** Errors and log lines contain our own words, codes and names only.
8. **Anything that work on a session writes goes through `publish` with that session's generation** — session fields, flags, retry times, `lastErr`, and every write to the store on the session's behalf, the actor cache included. Work started for an old session must not be able to change anything after the session was replaced. The work captures `sess`, `gen` and `principal` together, under `s.mu`, when it starts.
9. **Memory first, then the store.** A change to the session (expiry, cookies, the unsettled flag) is made in memory, then written. If the write fails the matching dirty flag stays set, the worker retries it (`actPersist`), and until it succeeds no operation returns data (`CodeStorage`). A dirty flag is cleared only by a successful write.

---

## E3-T1. Basic types

**Goal:** every declaration of contracts sections 2 to 8 that belongs to package `tara` and has no behaviour.

**Files:** `tara/consts.go`, `tara/clock.go`, `tara/errors.go`, `tara/types.go`, `tara/broker.go`, `tara/token.go`, `tara/errors_test.go`, `tara/token_test.go`. Delete `tara/doc.go` after moving its comment to `tara/types.go`.

**Do**
1. `consts.go`: the constant block of section 2.
2. `clock.go`: `Clock` and `RealClock` (`Now` returns `time.Now().Round(0)`, `After` returns `time.After(d)`).
3. `errors.go`: section 3, plus `ErrTransport`, `ErrExpired`, `ErrMaybeExpired`.
4. `types.go`: sections 4, 5 (the three structs and the `Client` interface; not the two functions), 6, and `Op` from section 7.
5. `broker.go`: section 8 — the `Broker` interface, `RunHooks`, `Options`, `State` and its constants, `Status`, `LoginMethod`, `LoginOptions`, `LoginView`. Not `Core`, `New`, `Start`, `Close`.
6. `token.go`: `NewAgentToken`, `HashAgentToken` (section 10).

**Tests:** `TestCodeOf` (nil → `""`; `*Error` → its code; a wrapped `*Error` → its code; `errors.New("x")` → `CodeUpstream`), `TestErrorString`, `TestNewAgentTokenFormat` (prefix `tb_`, 46 characters), `TestNewAgentTokensDiffer`, `TestHashAgentTokenIsSHA256`, `TestRealClockHasNoMonotonicReading` (`RealClock{}.Now().String()` does not contain `m=`).

**Accept:** `go test -race -count=1 ./tara/`

## E3-T2. Cookie jar

**Goal:** a cookie jar whose content can be saved and restored exactly.

**Files:** `tara/jar.go`, `tara/jar_test.go`.

**Do**
1. ```go
   type Jar struct{ /* mutex, cookies, dirty flag, now, allowInsecure */ }
   // now supplies the current time; allowInsecure lets Secure cookies travel over http (tests).
   func NewJar(now func() time.Time, allowInsecure bool) *Jar
   func (j *Jar) SetCookies(u *url.URL, cookies []*http.Cookie) // implements http.CookieJar
   func (j *Jar) Cookies(u *url.URL) []*http.Cookie             // implements http.CookieJar
   func (j *Jar) Snapshot() []store.Cookie                      // sorted by Domain, Path, Name
   func (j *Jar) Load(cookies []store.Cookie)                   // replaces the content, clears dirty
   func (j *Jar) Dirty() bool      // true if content changed since the last Load or ClearDirty
   func (j *Jar) ClearDirty()
   func (j *Jar) KeepOnly(host string) // drops every cookie whose Domain is not host (lower-cased)
   ```
2. Storing (`SetCookies`): the key is (Domain, Path, Name).
   - No `Domain` attribute: `Domain` = `u.Hostname()` lower-cased, `HostOnly = true`.
   - Otherwise: strip one leading dot, lower-case, `HostOnly = false`; ignore the cookie unless the request host equals that domain or ends with `"." + domain`.
   - A `Path` that is empty or does not start with `/` becomes the default path of the request (RFC 6265, section 5.1.4): the request path up to, but not including, its last `/`; `/` if that leaves nothing.
   - `MaxAge` takes precedence over `Expires`: `MaxAge < 0` deletes the stored cookie with that key; `MaxAge > 0` sets `Expires` to `now()` + MaxAge seconds. Only when `MaxAge == 0` is `Expires` looked at: a non-zero `Expires` before `now()` deletes the cookie.
   - Set the dirty flag only when the stored content actually changes (new cookie, different value or attributes, or a deletion).
3. Sending (`Cookies`): a stored cookie is sent when all hold: not expired; host matches (`HostOnly`: request host equals Domain; else equal or ends with `"." + Domain`); the path matches as RFC 6265 section 5.1.4 says — the request path equals the cookie path, or starts with it and either the cookie path ends with `/` or the next character of the request path is `/`; if `Secure`, the scheme is `https` or `allowInsecure` is true. Return them sorted by name; set only `Name` and `Value` on the returned cookies.

**Tests:** `TestHostOnlyNotSentToSubdomain`, `TestDomainCookieSentToSubdomain`, `TestForeignDomainRejected`, `TestPathMatch` (cookie paths `/`, `/api`, `/api/` against `/api`, `/api/x`, `/apix`), `TestDefaultPath`, `TestMaxAgeBeatsExpires`, `TestSecureNeedsHTTPS`, `TestSecureOverHTTPWhenAllowed`, `TestExpiryAndMaxAge`, `TestDeleteByMaxAge`, `TestSnapshotLoadRoundTrip` (HostOnly and Expires survive), `TestDirtyFlag` (setting an identical cookie again leaves it clean), `TestKeepOnly`.

**Accept:** `go test -race -count=1 ./tara/`

**Do not** use `net/http/cookiejar`. Do not call `time.Now` in this file.

## E3-T3. Fake clock

**Files:** `testutil/fakeportal/clock.go`, `testutil/fakeportal/clock_test.go`. Delete `testutil/fakeportal/doc.go` after moving its comment.

**Do**
```go
func NewFakeClock(start time.Time) *FakeClock
func (c *FakeClock) Now() time.Time
// After returns a buffered channel (capacity 1). d <= 0: the value is already in it.
func (c *FakeClock) After(d time.Duration) <-chan time.Time
// Advance moves the time forward and fires every waiter whose time has come.
func (c *FakeClock) Advance(d time.Duration)
// AdvanceUntil advances the clock by step, sleeps 1 ms of real time, and checks
// cond; it repeats until cond is true. After 2 s of real time it calls t.Fatalf.
// The total advance is therefore not exact: use it for "this eventually
// happens", never to count timer firings.
func (c *FakeClock) AdvanceUntil(t testing.TB, step time.Duration, cond func() bool)
// Eventually polls cond every 1 ms of real time without moving the clock.
// After 2 s it calls t.Fatalf.
func Eventually(t testing.TB, cond func() bool)
// Never checks for 50 ms of real time that cond stays false, without moving the clock.
func Never(t testing.TB, cond func() bool)
```
A timer that nobody listens to any more cannot be told apart from a live one, so there is deliberately no "number of waiters". Tests in this plan use only these three patterns: `AdvanceUntil` (something must eventually happen as time passes), `Never` with a frozen clock (something must not happen before time passes), and reading the core's own fields under `s.mu` (for exact values such as a backoff delay).
All methods are safe for concurrent use. `Now()` returns times without a monotonic reading (build them with `start.Add`, where `start` was passed through `.Round(0)`).

**Tests:** `TestAfterFiresOnAdvance`, `TestAfterZeroFiresAtOnce`, `TestAdvanceFiresOnlyDueWaiters`, `TestAdvanceUntil`, `TestEventuallyAndNever`, `TestConcurrentUse` (run with `-race`).

**Accept:** `go test -race -count=1 ./testutil/fakeportal/`

## E3-T4. Fake portal: sessions and routes

**Goal:** an in-process stand-in for a portal API with a server-side subject.

**Files:** `testutil/fakeportal/portal.go`, `testutil/fakeportal/portal_test.go`.

**Do**
1. The fake has three host names: `portal.test`, `govsso.test`, `tara.test`, all with scheme `https` — so that `Secure` cookies work in any cookie jar. No certificates are involved, because nothing listens on a real port: `Portal.Transport()` returns an `http.RoundTripper` that serves a request by calling the right handler directly (use `httptest.NewRecorder` and convert the recorded response to an `*http.Response`). A request to any other host fails with an error. In this task only `portal.test` has routes; the other two answer 404.
2. ```go
   type Portal struct {
   	URL       string     // "https://portal.test"
   	TARAURL   string     // "https://tara.test"
   	GovSSOURL string     // "https://govsso.test"
   	Clock     *FakeClock // starts at 2026-01-01T12:00:00Z
   }
   func New(t testing.TB) *Portal
   func (p *Portal) Transport() http.RoundTripper

   func (p *Portal) AddPerson(id, name string)
   func (p *Portal) AddChild(parentID, childID string)
   // NewSession creates an authenticated session for principalID without the
   // login flow and returns the cookie value.
   func (p *Portal) NewSession(principalID string) string
   func (p *Portal) Subject(session string) string
   func (p *Portal) SetSubject(session, id string) // as if the portal changed it by itself
   func (p *Portal) Expire(session string)
   func (p *Portal) SetTTL(d time.Duration)        // default 15 minutes
   func (p *Portal) SetData(path, subjectID string, body string)
   func (p *Portal) RequireAccept(path, accept string)
   func (p *Portal) SetStrictPersonalCode(b bool)
   func (p *Portal) Requests() []Recorded // every request received, in order
   func (p *Portal) ResetRequests()

   type Recorded struct {
   	Host, Method string
   	Path         string // decoded: r.URL.Path
   	EscapedPath  string // as sent: r.URL.EscapedPath()
   	RawQuery     string
   	Header       http.Header
   }
   ```
3. The session cookie is `__Host-SESSION`, `Path=/`, `Secure`, `HttpOnly`, no `Domain`. A request without a known, unexpired session cookie counts as "dead". A session expires when `Clock.Now()` passes its expiry or after `Expire`.
4. Routes of `portal.test`:

   | Request | Behaviour |
   | --- | --- |
   | `GET /sso/token-info` | dead: 401, empty. Else 200 `{"expiresAt":<unix>,"amr":"smartid"}` |
   | `GET /sso/refresh` | dead: 401. Else set expiry to now + TTL; 200, empty body, no `Set-Cookie` |
   | `GET /api/auth/current-user` | dead: 403, empty. Else 200 `{"idCode":"<subject>","name":"<name>","representationTypes":["SELF"]}`; when the subject is not the principal the last field is `["CHILD1"]`. Does not require `x-upp-personal-code` |
   | `PUT /api/auth/current-user` | dead: 403. `Content-Type` not exactly `application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8`: 415. Body not `{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"<id>"}}`: 400. Target is the principal or a child of the principal: set the subject, 200, empty body. Otherwise 404 with body `{"code":"","params":{}}` |
   | `GET /api/auth/representatives` | dead: 403. Missing `x-upp-personal-code`: 400. Subject is the principal: its children as `{"result":[{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"<id>"},"givenName":"<first word of name>","familyName":"<rest>","types":["CHILD1"]}]}`. Subject is a child: its parents with `"types":["MOTHER1"]` |
   | any other `GET /api/...` | dead: 403. Missing `x-upp-personal-code`: 400, empty. Strict mode on and the header differs from the subject: 403. `RequireAccept` set for the path and the `Accept` header differs: 406. Otherwise 200 with the body from `SetData(path, subject, ...)`, or `{"result":[],"subject":"<subject id>"}` when none was set |
   | anything else | 404 |

5. All state is guarded by one mutex, which is **never held while a handler waits** for anything. Every request is appended to the log before it is handled.

**Tests:** one test per row of the table, plus `TestExpiryByClock`, `TestRefreshSlides`, `TestUnknownHostFails`, `TestEscapedPathRecorded` (request `/api/doc/a%2Fb`).

**Accept:** `go test -race -count=1 ./testutil/fakeportal/`

**Do not** import any package of this module. Do not open a network listener.

## E3-T5. Fake portal: failures and switch modes

**Files:** `testutil/fakeportal/faults.go`, `testutil/fakeportal/faults_test.go`, `testutil/fakeportal/portal.go` (call the new checks from the handlers).

**Do**
```go
// FailNext makes the next request with this method and path answer status with body.
func (p *Portal) FailNext(method, path string, status int, body string)
// FailAlways does the same for every such request until ClearFailures.
func (p *Portal) FailAlways(method, path string, status int, body string)
func (p *Portal) ClearFailures()
// TransportErrorNext makes the next request with this method and path fail in
// the transport (the RoundTripper returns an error; no response).
func (p *Portal) TransportErrorNext(method, path string)
// Hold makes requests with this method and path wait until release is called
// or the request's context ends.
func (p *Portal) Hold(method, path string) (release func())
func (p *Portal) SetSwitchMode(m SwitchMode)
func (p *Portal) SetChildToChildDenied(b bool)
// SetCookieNext adds a Set-Cookie header with this cookie to the next response
// for this method and path.
func (p *Portal) SetCookieNext(method, path string, c *http.Cookie)
// WaitRequest blocks until a request with this method and path has arrived
// (also one that is being held). After 2 s of real time it calls t.Fatalf.
func (p *Portal) WaitRequest(t testing.TB, method, path string)
// ApplyPending performs the switch that SwitchApplyLate postponed.
func (p *Portal) ApplyPending()

type SwitchMode int
const (
	SwitchNormal        SwitchMode = iota
	SwitchApplyThenHang            // apply, then block until the request's context ends
	SwitchError500                 // answer 500, do not apply
	SwitchError500Applied          // apply, then answer 500
	SwitchOKNotApplied             // answer 200, leave the subject unchanged
	SwitchApplyLate                // answer 500 now; apply the switch when the test calls ApplyPending
)
```
Failures are checked before the route's own logic. `SetChildToChildDenied(true)`: a PUT whose current subject is a child and whose target is a different child answers 404.

**Tests:** `TestFailNextIsOneShot`, `TestFailAlways`, `TestTransportErrorNext`, `TestHoldAndRelease`, `TestHoldEndsWithContext`, one test per `SwitchMode`, `TestChildToChildDenied`, `TestSetCookieNext`, `TestWaitRequestSeesHeldRequest`.

**Accept:** `go test -race -count=1 ./testutil/fakeportal/`

## E3-T6. Session and client

**Needs EM-T2** (`tara.ValidateService`, `tara.CheckRequest`).

**Goal:** the object that holds one portal session, and the real `Client`.

**Files:** `tara/session.go`, `tara/client.go`, `tara/client_test.go`, `tara/testsvc_test.go`.

**Do**
1. `session` as defined at the top of this file, and
   ```go
   func newSession(gen uint64, userAgent string, cookies []store.Cookie, transport http.RoundTripper, now func() time.Time, allowInsecure bool) *session
   ```
   It creates a `Jar`, loads the cookies, and an `*http.Client` with that jar, that transport, `Timeout: RequestTimeout`, and `CheckRedirect` returning `http.ErrUseLastResponse`.
2. ```go
   type client struct {
   	sess   *session
   	def    Service
   	agent  bool            // agent mode
   	closed *atomic.Bool    // set when the operation is over; nil for service-mode clients
   	opCtx  context.Context // the operation's context; nil for service-mode clients
   }
   ```
   `Do`: if `closed` is set → `Errf(CodeBadRequest, "operation is over")`. Then `CheckRequest`. If `opCtx != nil`, the request must end when either `ctx` or `opCtx` ends, so that a handler cannot escape the operation's deadline by passing another context: derive `rctx, cancel := context.WithCancel(ctx)`, register `stop := context.AfterFunc(opCtx, cancel)`, and `defer stop()` and `defer cancel()`. Then build the request with `http.NewRequestWithContext(rctx, ...)`:
   - `User-Agent` is always `sess.userAgent`; `Accept-Language` is always `et,en;q=0.8`; then every header from `req.Header`.
   - Send, and apply "What `Client.Do` returns" from contracts section 5.
3. ```go
   const DefaultUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"
   ```
4. `tara/testsvc_test.go` (package `tara`, test-only) defines `testService`, implementing `Service` and `IdentityService` against a `*fakeportal.Portal`, with origin `p.URL`:

   | Endpoint name | Method | Path | Query | AgentReadable | StateChanging |
   | --- | --- | --- | --- | --- | --- |
   | `token-info` | GET | `/sso/token-info` | | no | no |
   | `refresh` | GET | `/sso/refresh` | | no | yes |
   | `current-user` | GET | `/api/auth/current-user` | | yes | no |
   | `switch` | PUT | `/api/auth/current-user` | | no | yes |
   | `representatives` | GET | `/api/auth/representatives` | `type` | no | no |
   | `data` | GET | `/api/data` | `q` | yes | no |
   | `doc` | GET | `/api/doc/{id}` | | yes | no |

   Its methods implement the status mapping table of `docs/service-contract.md` literally: `Liveness` reads `token-info` (401 → `ErrExpired`, 403 → `ErrMaybeExpired`); `Refresh` reads `refresh` then calls `Liveness`; `CompleteLogin` calls `Current` then `Liveness`; `Current` reads `current-user` without `x-upp-personal-code`; `Switch` sends the PUT with the content type and body of E3-T4's table; `ListActors` calls `Current`, then reads `representatives` with `type=TRUST,GRD,CHILD,TRUSTEE,GUARDIAN,MOTHER,FATHER` and the principal's id as `x-upp-personal-code`. `LoginStart()` returns `p.URL + "/sso/login?redirect_uri=" + url.QueryEscape(p.URL+"/toolaud/et/")`. `LoginHosts()` returns nil. All tests of this epic build the core with `Transport: p.Transport()`, `TARABase: p.TARAURL`, `GovSSOHost: "govsso.test"`, `Clock: p.Clock`; `AllowInsecureHTTP` stays false.

**Tests** (against the fake, through `p.Transport()`): `TestUndeclaredEndpoint`, `TestAgentModeBlocksNonReadable`, `TestPathArgEscaped` (value `a/b+c` → the fake records `EscapedPath` `/api/doc/a%2Fb+c`), `TestRedirectIsError` (`FailNext` with 302), `TestTransportError` (both `CodeOf == CodeUpstream` and `errors.Is(err, ErrTransport)`), `TestNon2xxIsNotAnError`, `TestHeadersSent`, `TestClosedClient`, `TestResponseTooLarge`, `TestOpContextCutsRequest` (`Hold` a request; `Do` is called with `context.Background()`; cancelling `opCtx` ends it with `CodeTimeout`).

**Accept:** `go test -race -count=1 ./tara/`

## E3-T7. Core skeleton, status, enable and disable

**Goal:** `New`, `Start`, `Statuses`, `Status`, `Enable`, `Disable`, `publish` — the workers exist but do nothing yet.

**Files:** `tara/core.go`, `tara/svc.go`, `tara/core_test.go`.

**Do**
1. `svc.go`: declare `svc`, `session`, `job`, `jobResult`, `loginAttempt`, `action` and its constants exactly as at the top of this file (move `session` here if E3-T6 put it elsewhere and add `nextRefreshAt`), plus `publish` (rule 4), `signal` (rule 5) and `failPending`.
2. `core.go`: declare `Core`. `New`: require `Store` and at least one service; `ValidateService` each; reject duplicate names; apply the defaults of section 8; build one `svc` per service with `state = StateDisabled`; `switchTimeout = SwitchTimeout`; `shutdownGrace = ShutdownGrace`; create `workCtx`.
3. `func (c *Core) Start() error`: first do all the reading from the store, for every service; if any read fails, return the error without starting a worker. Only then start the workers and return nil. For every service read `store.ServiceEnabled`. Disabled stays `StateDisabled`. Enabled becomes `StateNotConnected` with reason `"never"` (recovery arrives in E3-T15). Load the principal from the store if present. Then, for each service, `wg.Add(1)` and start `c.worker(s)`. In this task `worker` is:
   ```go
   func (c *Core) worker(s *svc) {
   	defer c.wg.Done()
   	<-c.workCtx.Done()
   }
   ```
4. A temporary `Close` (replaced in E3-T10), inside `c.closeOnce.Do`: for every service set `closing = true` under `s.mu` and `signal`; then `c.cancelWork(); c.wg.Wait()`.
5. `Status` and `Statuses` copy fields under `s.mu`. `Unsettled` is `sess != nil && !sess.unsettledSince.IsZero()`. Unknown service: `Errf(CodeBadRequest, "unknown service")`.
6. `Enable(service, by)`: under `s.mu`: `store.SetServiceEnabled(name, true, &store.AuditRow{Kind: "admin", Agent: by, Service: name, Tool: "enable", Outcome: "ok", At: now})`; on success, if the state was `StateDisabled` it becomes `StateNotConnected` / `"never"`. A store error is returned as `Errf(CodeStorage, "could not save")` and nothing changes.
7. `Disable(service, by)`, under `s.mu`, in this order: `store.DisableService(name, &store.AuditRow{... Tool: "disable" ...})` (one transaction: flag off, session row deleted, audit row). On a store error return `CodeStorage` and change nothing. On success: if `s.login != nil` call its `cancel` and set `login = nil`; `gen++`; `sess = nil`; `state = StateDisabled`; `reason = ""`; all flags, retry times and dirty flags back to zero; `failPending(Errf(CodeNotConnected, "service disabled"))`; send that same error to every channel in `discoverWaiters` and empty the list. After unlocking, `signal`.
8. A compile-time check in `core.go`: `var _ Broker = (*Core)(nil)`. The methods not written yet (`BeginLogin`, `Login`, `CancelLogin`, `Run`, `Actors`, `Rediscover`) are added as stubs that return `Errf(CodeBadRequest, "not implemented")` or zero values.

**Tests:** `TestNewValidates`, `TestStartReadsEnabledFlag`, `TestEnableWritesAudit`, `TestDisableDeletesSessionKeepsPrincipal` (seed the store by hand), `TestDisableFailsPendingJobs` (put two jobs into `pending` by hand), `TestEnableStorageError` (close the store first → `CodeStorage`, state unchanged), `TestPublishDropsStaleGeneration`, `TestPublishRunsUnderMutex` (inside `fn`, `s.mu.TryLock()` is false), `TestStatusUnknownService`.

**Accept:** `go test -race -count=1 ./tara/`

## E3-T8. Queue and cancellation

**Goal:** `Run` admits operations into a bounded queue; the worker takes them one at a time; a caller can give up.

**Files:** `tara/worker.go`, `tara/run.go`, `tara/run_test.go`, `tara/core.go` (remove the placeholder worker and the `Run` stub).

**Do**
1. Test hook in `core.go`: `func (c *Core) adoptSession(service string, principal Actor, sess store.Session) error` — `store.SaveLogin`, then under `s.mu`: `gen++`, build the `session` (with `setExpiry`, below), `state = StateConnected`, `reason = ""`, set `principal`; then `signal`.
   ```go
   // setExpiry records a verified expiry and decides when to refresh next:
   // at exp - RefreshMargin, but never earlier than now + RetryMin (a portal
   // with a very short lifetime must not make the worker refresh in a loop).
   func (sess *session) setExpiry(exp, now time.Time)
   ```
2. The worker is a loop around one decision function:
   ```go
   // next decides, under s.mu, what the worker does now. For actJob it removes
   // the first job from pending, sets s.running and returns it. For actWait it
   // returns how long to wait; wait == 0 means "until woken".
   func (c *Core) next(s *svc, now time.Time) (a action, j *job, wait time.Duration)
   ```
   In this task `next` knows only: `closing && running == nil` → `failPending(Errf(CodeNotConnected, "shutting down"))` and return `actExit`; `state == StateConnected && len(pending) > 0` → `actJob`; otherwise `actWait` with `wait == 0`.
   The loop, written out:
   ```go
   func (c *Core) worker(s *svc) {
   	defer c.wg.Done()
   	for {
   		if c.workCtx.Err() != nil { // the grace period is over
   			s.mu.Lock()
   			s.failPending(Errf(CodeNotConnected, "shutting down"))
   			s.mu.Unlock()
   			return
   		}
   		now := c.clock.Now()
   		s.mu.Lock()
   		a, j, wait := c.next(s, now)
   		s.mu.Unlock()
   		switch a {
   		case actExit:
   			return
   		case actJob:
   			c.execute(s, j)
   			s.mu.Lock()
   			s.running = nil
   			s.mu.Unlock()
   		case actWait:
   			var timer <-chan time.Time // nil: never fires
   			if wait > 0 {
   				timer = c.clock.After(wait)
   			}
   			select {
   			case <-s.wake:
   			case <-timer:
   			case <-c.workCtx.Done():
   			}
   		}
   	}
   }
   ```
   Later tasks add cases to the `switch`. For every case that works on the session (`actRecover`, `actPersist`, `actRefresh`, `actDiscover`) the worker captures what the work needs **in the same locked section as `next`**, before unlocking: `sess := s.sess`, `gen := s.gen`, a copy of `*s.principal`, and for `actDiscover` also the `discoverWaiters` list (emptied) with `needDiscover = false`. The handler gets only this snapshot and never reads `s.sess` itself. So the locked section becomes:
   ```go
   s.mu.Lock()
   a, j, wait := c.next(s, now)
   snap := s.snapshot(a) // sess, gen, principal, waiters; zero value for actWait, actExit, actJob
   s.mu.Unlock()
   ```
   `next` returns a session action only when `s.sess != nil`.
3. `execute(s, j)` in this task: lock `s.mu`; copy `s.sess`, `s.gen` and `*s.principal` into local variables; **unlock**. If the session is nil or the generation differs from `j.gen`: call `j.hooks.Reject` (if not nil) with `Errf(CodeNotConnected, "session changed")` and deliver that error. Otherwise call `j.fn(c.workCtx, &Op{Principal: principal, Subject: principal, Now: now})` (no client yet) — with the mutex **not** held — and send the `jobResult` on `j.done`.
4. `Run`. "Reject with E" means: call `hooks.Reject(E)` if it is not nil, then return E.
   1. Unknown service → reject with `CodeBadRequest`. `!store.Healthy()` → reject with `CodeStorage`.
   2. Lock `s.mu` and decide; unlock before rejecting. `closing` → `CodeNotConnected` "shutting down". State not `StateConnected` → `CodeNotConnected` (message `"recovering"` in `StateRecovering`, else `"log in through the dashboard"`). `len(pending) >= QueueSize` → `CodeQueueFull`. Otherwise append a job with `gen = s.gen`.
   3. `signal`. Wait for `j.done` or `ctx.Done()`.
   4. A result arrived: if `res.rejected`, reject with `res.err`. Otherwise return it (the worker has already called the hooks that apply).
   5. `ctx.Done()`: lock `s.mu`. **First** try to take a result that is already there: `select { case res := <-j.done: ...; default: }`. If there is one (for example `Disable` failed the job at the same moment), unlock and handle it exactly as in step 4 — otherwise nobody would call `Reject` for it. If there is none: if the job is still in `pending`, remove it, unlock, and reject with `Errf(CodeTimeout, "caller gave up")` — it never ran. Otherwise (the worker has it) set `j.abandoned = true`, unlock, and return that error **without** calling `Reject`: the worker will call the hooks itself.

**Tests** (the helper `eventually(t, cond)` polls with real 2 ms sleeps for up to 2 s)
- `TestRunSerialises`: 5 concurrent `Run` calls; each `fn` checks no other `fn` is active.
- `TestRunQueueFull`: block the worker inside one `fn`, admit `QueueSize` more, the next returns `CodeQueueFull`.
- `TestRunCallerGivesUpWhileQueued`: its `fn` never runs, and the queue has one free place again.
- `TestRunCallerGivesUpWhileRunning`: `fn` runs to the end; `Run` returned `CodeTimeout` before that.
- `TestRunNotConnected`, `TestRunRecoveringMessage`, `TestRunStorageFailed`.
- `TestRunStaleGeneration`: admit a job while the worker is blocked, call `Disable` → the job gets `CodeNotConnected` "service disabled".
- `TestRunUnknownService`.
- `TestRejectCalledExactlyOnce`: a table over every rejection above (not connected, queue full, gave up while queued, disabled while queued, shut down while queued): `Reject` is called once with the returned error.
- `TestNoRejectWhenAbandonedWhileRunning`: the caller gives up while `fn` runs → `Reject` is never called.
- `TestWorkerExitsOnWorkCtx`: cancel `workCtx` directly → the worker returns and queued jobs are failed.
- `TestFnRunsWithoutMutex`: inside `fn`, `s.mu.TryLock()` succeeds.

**Accept:** `go test -race -count=1 ./tara/`

**Do not** start a goroutine per operation. Do not use a channel as the queue.

## E3-T9. Operation execution

**Goal:** the full life of one operation, except identity and refresh: budget, hooks, the client, cleanup.

**Files:** `tara/execute.go`, `tara/persist.go`, `tara/execute_test.go`, `tara/broker_contract_test.go`, `tara/worker.go` (move `execute` out).

**Do**

First, `tara/persist.go`:
```go
// persist writes what is in memory but not yet stored: cookies (when the jar
// is dirty or cookiesDirty is set), the expiry (expiryDirty), the unsettled
// flag (unsettledDirty). It runs through publish(gen, ...), so it does nothing
// for a replaced session. A write that succeeds clears its flag (and
// jar.ClearDirty()); one that fails sets it and sets persistRetryAt = now + RetryMin.
// It reports whether everything is saved now.
func (c *Core) persist(s *svc, sess *session, gen uint64) (clean bool)
```
`persist` is called at the end of **every** piece of work on a session — an operation, a refresh, a recovery, a discovery — whether that work succeeded or failed.

`execute(s, j)` performs these steps in order. "Deliver" means: send the `jobResult` on `j.done`. "Reject" means: call `j.hooks.Reject(err)` if not nil, then deliver `err`.

1. Under `s.mu`: take `sess`, `gen`, `principal`. If `sess == nil || gen != j.gen` → reject with `CodeNotConnected` "session changed"; stop.
2. `!store.Healthy()`, or `!c.persist(s, sess, gen)` → reject with `CodeStorage`; stop.
3. Budget: `remaining := sess.expiresAt.Sub(now) - RefreshReserve`. If `remaining < MinOpBudget` → reject with `Errf(CodeTimeout, "session about to expire")`; stop. (E3-T14 inserts a refresh attempt here.)
4. `opCtx, cancel := context.WithTimeout(c.workCtx, remaining)`; `defer cancel()`. The operation's context comes from the core, not from the caller.
5. If `j.hooks.Authorize != nil`: call it with the principal. An error → deliver it; stop. `Finish` is not called.
6. From here on `Finish` will be called exactly once. Run the body with a `recover`:
   1. Subject: in this task, if `j.actorID` is `""` or the principal's id the subject is the principal; anything else is `Errf(CodeActorRefused, "unknown actor")`. (E3-T11 replaces this.)
   2. Create an agent-mode `client` with a fresh `closed` flag and `opCtx: opCtx`. Call `j.fn(opCtx, &Op{Client: cl, Subject: subject, Principal: principal, Now: now})`.
   3. Set `closed` — also when `fn` panicked.
   4. A panic becomes `Errf(CodeUpstream, "internal error")` and a nil result.
7. Error shaping: an error that is not a `*Error` and is not `ErrMaybeExpired` / `ErrExpired` becomes `Errf(CodeUpstream, "upstream failure")`. Log `service`, the string `"operation failed"` and the code — never the error text. (E3-T13 handles the two expiry errors.)
8. `clean := c.persist(s, sess, gen)`.
9. If `!clean || !store.Healthy()`: the result becomes nil and the error `Errf(CodeStorage, "could not save state")`.
10. If `j.hooks.Finish != nil`: `result, err = Finish(subject, result, err)`.
11. Deliver.

**Tests**
- `TestExecuteHappyPath`: `fn` reads `data` through `op.Client`; the fake saw the request.
- `TestAuthorizeErrorSkipsFnAndFinish`.
- `tara/broker_contract_test.go`: the hook-order cases named in EM-T1 ("Keeping the fake honest"), run against a real `Core` on the fake portal.
- `TestFinishCalledOnceOnSuccess`, `TestFinishCalledOnFnError`, `TestFinishCalledOnPanic`, `TestFinishCalledWhenCallerGaveUp` (the caller's context ends while `fn` is blocked; release; `Finish` still runs once).
- `TestFinishCanReplaceResult`.
- `TestClientClosedAfterHandler`: keep `op.Client` in a variable; after `Run` returns, `Do` returns `CodeBadRequest` "operation is over".
- `TestBudgetTooSmall`: fake clock leaves less than `RefreshReserve + MinOpBudget`, and `FailAlways("GET", "/sso/refresh", 502, "")` is set (so that this test stays valid when E3-T14 adds a refresh attempt) → `CodeTimeout`, `Reject` called.
- `TestOpContextNotCallers`: cancel the caller's context while `fn` runs; inside `fn`, `ctx.Err()` stays nil.
- `TestUnknownErrorIsSanitised`: `fn` returns `errors.New("secret body text")`; the returned error text does not contain `secret`.
- `TestCookiesPersistedAfterOperation`: `SetCookieNext` on the data path; after `Run` the store has the cookie.
- `TestStorageFailureWithholdsResult`: close the store inside `fn` → `CodeStorage`, result nil.
- `TestDirtyStateBlocksNextOperation`: set `s.cookiesDirty = true` by hand with a closed store → the next `Run` is rejected with `CodeStorage`.
- `TestActorOtherThanPrincipalRefused`.

**Accept:** `go test -race -count=1 ./tara/`

## E3-T10. Shutdown

**Goal:** `Close` as specified in contracts section 8.

**Files:** `tara/close.go`, `tara/close_test.go`, `tara/core.go` (remove the temporary `Close`).

**Do**
1. `Close`, inside `c.closeOnce.Do`:
   1. For every service, under `s.mu`: `closing = true`; `failPending(Errf(CodeNotConnected, "shutting down"))`; send that error to every `discoverWaiters` channel and empty the list; if `login != nil`: call its `cancel` and set `login = nil` and, if the state is `StateLoggingIn`, `state = StateNotConnected` — a login that completes after this point finds that it is no longer the current attempt and stores nothing. Then `signal`.
   2. Wait for `c.wg` in a goroutine that closes a channel. Wait for that channel, or for `c.shutdownGrace` of real time (`context.WithTimeout(context.Background(), c.shutdownGrace)`).
   3. If the grace ran out: `c.cancelWork()`. This cancels the context of running operations.
   4. Wait for `c.wg` without a limit. An identity switch in flight has its own detached timeout (E3-T11) and finishes within `switchTimeout`.
2. `next` already returns `actExit` when `closing && running == nil`, and the worker loop already returns when `workCtx` is cancelled.

**Tests:** `TestCloseFailsQueued`, `TestCloseWaitsForRunning` (a running `fn` finishes normally and its `Finish` runs before `Close` returns), `TestCloseCancelsAfterGrace` (grace 100 ms; `fn` blocks on `ctx.Done()` → released), `TestRunAfterClose` (`CodeNotConnected` "shutting down"), `TestCloseTwice`.

**Accept:** `go test -race -count=1 ./tara/`

## E3-T11. Identity: checking and a plain switch

**Goal:** before `fn` runs, the session is verified to resolve to the wanted actor. This task covers the paths where nothing goes wrong.

**Files:** `tara/identity.go`, `tara/identity_test.go`, `tara/execute.go` (step 6.1).

**Do** — `func (c *Core) ensureSubject(ctx context.Context, s *svc, sess *session, gen uint64, principal Actor, want string) (Actor, error)`. `P` is `principal.ID`. Portal calls use a service-mode client.

1. If `s.ident == nil`: `want` must be `""` or `P`, else `Errf(CodeActorRefused, "this service has no other identities")`. Return the principal.
2. If `want == ""`, set `want = P`.
3. If `want != P`: look `want` up in `store.ListActors(service, P)`. A store error → `Errf(CodeStorage, "could not read the actor list")`. Not found → `Errf(CodeActorRefused, "unknown actor")`. Found with `Switchable == "no"` → `Errf(CodeActorRefused, "the portal does not allow acting as this identity")`. No portal request in any of these cases.
4. `cur, err := s.ident.Current(ctx, cl)`. If `err != nil` → return `identityErr(err)`. Never look at `cur` when `err != nil`.
5. If `cur.ID == want` → return `cur`.
6. `res, err := c.switchTo(ctx, s, sess, want)` (below).
7. In this task handle only `SwitchApplied`: `after, err := s.ident.Current(ctx, cl)`; `err != nil` → `identityErr(err)`; `after.ID != want` → `Errf(CodeUpstream, "identity could not be verified")`; else, when `want != P`, `c.setSwitchable(s, gen, P, want, "yes")`, and return `after`. `setSwitchable` is a small helper that calls `store.SetSwitchable` inside `publish(gen, ...)` (rule 8). Every other `res` → `Errf(CodeUpstream, "identity switch failed")` (E3-T12 replaces this line).

`switchTo`:
```go
func (c *Core) switchTo(ctx context.Context, s *svc, sess *session, id string) (SwitchResult, error)
```
- Budget: if `sess.expiresAt.Sub(now) - RefreshReserve < c.switchTimeout` → return `SwitchProtocol, Errf(CodeTimeout, "not enough time to switch identity")` (the caller returns that error). Nothing is sent.
- If `s.closing` (read under `s.mu`) → same, with message `"shutting down"`.
- `sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.switchTimeout)`; `defer cancel()`. The switch cannot be cancelled by the caller, the operation deadline or shutdown.
- Return `s.ident.Switch(sctx, cl, id)`.

`identityErr(err)`: if `errors.Is(err, ErrMaybeExpired)` or `errors.Is(err, ErrExpired)` → return `err` unchanged; if it is a `*Error` with `CodeTimeout` or `CodeStorage` → unchanged; otherwise `Errf(CodeUpstream, "identity check failed")`. **Every** error from `Current`, `Switch` or `switchTo` anywhere in `tara/identity.go` goes through this function before anything else is decided, so that an expired session is always recognised as such (E3-T13) and a switch that was never sent is never treated as ambiguous. One exception, because a timeout can also mean "sent, answer unknown": a `CodeTimeout` is passed through **only** when it comes with `SwitchProtocol` from `switchTo`'s own checks before sending (budget, shutdown). A `CodeTimeout` or any other error that comes with `SwitchAmbiguous` is ambiguous: the request may have reached the portal.

In `execute` step 6.1 call `ensureSubject`; on error skip `fn` (the error goes through steps 7 to 11 as usual).

**Tests** (fake: principal `P`, children `A` and `B`; seed the actor cache by hand)
- `TestAsPrincipalNoSwitch`: one `current-user` GET, no PUT.
- `TestAsChildSwitchesAndVerifies`: the request log is GET, PUT, GET, then the data request; `fn` sees `Subject.ID == A`; the cache says `yes` for `A`.
- `TestNotSwitchedBack`: afterwards the fake's subject is still `A`.
- `TestPortalChangedSubjectBehindOurBack`: `SetSubject(session, A)`, call as `P` → the core switches to `P`.
- `TestUnknownActorRefusedWithoutRequests`, `TestKnownNoRefusedWithoutRequests`.
- `TestCurrentErrorStopsOperation`: `FailNext("GET", "/api/auth/current-user", 500, "")` → `CodeUpstream`; `fn` did not run.
- `TestVerifyMismatchAfterSwitch`: `SwitchOKNotApplied` → `CodeUpstream`; `fn` did not run.
- `TestSwitchBudget`: call `switchTo` directly on a session with less than `switchTimeout` left → `CodeTimeout`; no PUT was sent.
- `TestSwitchNotCutByCaller`: `switchTimeout = 300 ms`; `Hold("PUT", "/api/auth/current-user")`; cancel the caller's context after 50 ms; assert that 150 ms later the PUT is still held (its context has not ended); release.

**Accept:** `go test -race -count=1 ./tara/`

**Do not** remember "the subject is X" between operations to skip step 4.

## E3-T12. Identity: refusals, ambiguity, the unsettled flag

**Goal:** every other outcome of a switch.

**Files:** `tara/identity.go`, `tara/unsettled.go`, `tara/identity_refusal_test.go`, `tara/execute.go`.

**Do**
1. `func (c *Core) markUnsettled(s *svc, sess *session, gen uint64)`: `publish(gen, ...)` → `sess.unsettledSince = now`; `s.unsettledDirty = true`. Then `c.persist(s, sess, gen)`. The flag is in memory at once; if it cannot be written, rule 9 keeps data from being returned until it is.
2. One rule for the whole of this task — **the pass-through rule**: whenever `Current`, `Switch` or `switchTo` returns an error for which `identityErr(err)` returns the error unchanged (an expiry sentinel, `CodeTimeout`, `CodeStorage`), return it at once. It is not a refusal, not ambiguous, and the session is **not** marked unsettled. This applies to every call below, including read-backs and the calls of step 3. The exception stated in E3-T11 holds everywhere: when the result is `SwitchAmbiguous` and the error is not an expiry sentinel, the session **is** marked unsettled and no data is returned, whatever the error's code. "Failed" in the table means: an error that is left after the pass-through rule.
   Replace step 7 of `ensureSubject` with the full table. By `res`:

   | `res` | Do |
   | --- | --- |
   | `SwitchApplied` | as in E3-T11, except that a failed or mismatching read-back now calls `markUnsettled` before returning `CodeUpstream` |
   | `SwitchDenied` | read back: `chk, err := Current`. If it failed or `chk.ID != cur.ID` → `markUnsettled`, return `Errf(CodeUpstream, "identity switch did not complete")`. Otherwise: if `cur.ID == P` → `c.setSwitchable(s, gen, P, want, "no")`, return `Errf(CodeActorRefused, "the portal does not allow acting as this identity")`. If `cur.ID != P` → go to step 3 |
   | `SwitchProtocol` | read back the same way; unchanged → `Errf(CodeUpstream, "identity switch rejected")`; changed or failed → `markUnsettled`, `CodeUpstream` |
   | `SwitchAmbiguous` | `markUnsettled`; return `Errf(CodeUpstream, "identity switch did not complete")` |

3. Refusal while the session was on another represented person (`cur.ID != P`): the refusal may only mean "not from here". `switchTo(P)`; anything but `SwitchApplied` followed by a `Current` that returns `P` → `markUnsettled`, `CodeUpstream`. Then `switchTo(want)` once more: `SwitchApplied` and verified → record `"yes"`, success; `SwitchDenied` (with an unchanged read-back, which must now be `P`) → record `"no"`, `CodeActorRefused`; anything else → `markUnsettled`, `CodeUpstream`.
4. In `execute`: read `wasUnsettled := !sess.unsettledSince.IsZero()` at step 1. After `fn` returned without error, if `wasUnsettled` and `s.ident != nil`:
   - `end, err := s.ident.Current(...)`. If `err != nil` or `end.ID != subject.ID` → drop the result; the error becomes `Errf(CodeUpstream, "identity changed during the call")`.
   - An expiry sentinel from this read is kept as it is (E3-T13 handles it); the result is dropped all the same.
   - Only after a successful matching read: if `now.Sub(sess.unsettledSince) >= UnsettledWindow` → `publish` → `sess.unsettledSince = time.Time{}`, `s.unsettledDirty = true`; the `persist` of step 8 writes it.

**Tests**
- `TestDeniedFromPrincipalRecordsNo`: an adult who is not a child, cache `unknown` → `CodeActorRefused`; cache `no`; a second call makes no request.
- `TestDeniedFromChildRetriesViaPrincipal`: `SetChildToChildDenied(true)`, subject `A`, call as `B` → success; cache for `B` is `yes`.
- `TestDeniedFromChildThenDeniedFromPrincipal`: → `no`.
- `TestProtocolFailure`: `FailNext("PUT", ..., 415, "")` → `CodeUpstream`, not unsettled, cache unchanged.
- `TestAmbiguousSwitchFlagsUnsettled`: `SwitchError500` → `CodeUpstream`; `Status.Unsettled`; the store row has `unsettled_since`.
- `TestDeniedButSubjectChanged`: answer 404 while the fake applies the switch (use `FailNext` 404 together with `SetSubject` from a `Hold` release) → unsettled, not `no`.
- `TestSwitch401ReturnsMaybeExpired`: the error reaching step 7 of `execute` satisfies `errors.Is(err, ErrMaybeExpired)` (assert via a test seam: call `ensureSubject` directly).
- `TestUnsettledEndCheckDiscardsResult`: flag the session; inside `fn` call `SetSubject(session, B)` → `CodeUpstream`, nil result.
- `TestUnsettledEndCheckErrorDiscardsResult`: the end read fails with 500 → `CodeUpstream`.
- `TestUnsettledClearsAfterWindow`, `TestUnsettledNotClearedOnMismatch`.
- `TestLateSwitchCaughtByEndCheck`: `SwitchApplyLate`: first call fails and flags; second call as `P`; inside `fn` call `p.ApplyPending()` (the late switch lands) → result discarded.
- `TestFallbackKeepsExpiry`: in the path of step 3, the switch to `P` answers 401 → the error satisfies `errors.Is(err, ErrMaybeExpired)`; the session is not flagged unsettled.
- `TestAmbiguousTimeoutFlagsUnsettled`: `SwitchApplyThenHang` with a short `switchTimeout` → the plugin returns `SwitchAmbiguous` with a timeout → the session is flagged unsettled.
- `TestFallbackBudget`: too little time for the second switch → `CodeTimeout`; not unsettled.
- `TestUnsettledWriteFailure`: the store is closed when the session is flagged → `Status.Unsettled` is true in memory, `s.unsettledDirty` is set, and the next `Run` is rejected with `CodeStorage`.
- `TestStaleSwitchableWrite`: capture a generation, `Disable`, then call `setSwitchable` with the old generation → the store is unchanged.

**Accept:** `go test -race -count=1 ./tara/`

## E3-T13. Confirming expiry

**Goal:** tell a dead session from a refused resource.

**Files:** `tara/expiry.go`, `tara/expiry_test.go`, `tara/execute.go` (step 7).

**Do**
1. `func (c *Core) expire(s *svc, gen uint64, reason string)`: `publish(gen, ...)` → `store.DeleteSession`; `gen++`; `sess = nil`; `state = StateNotConnected`; `reason` as given; all flags, retry times and dirty flags back to zero; `failPending(Errf(CodeNotConnected, "session expired"))`; the same error to every `discoverWaiters` channel, and empty the list. If `DeleteSession` fails, still make the in-memory change (a dead session must not be used) and set `lastErr = CodeStorage`.
2. `func (c *Core) confirmExpiry(ctx context.Context, s *svc, sess *session, gen uint64) (expired bool, err error)`: call `def.Liveness`.
   - `errors.Is(err, ErrExpired)` → `expire(s, gen, "expired")`; return `true, nil`.
   - `err == nil` → `publish` → `sess.setExpiry(exp, now)`, `s.expiryDirty = true` (`refreshedAt` is not changed); the next `persist` writes it; return `false, nil`.
   - any other error → return `false, Errf(CodeUpstream, "could not check the session")`.
3. `execute` step 7, before the generic shaping: if `errors.Is(err, ErrMaybeExpired) || errors.Is(err, ErrExpired)`:
   - `expired, cerr := confirmExpiry(...)`.
   - `expired` → `Errf(CodeNotConnected, "session expired")`.
   - `cerr != nil` → `cerr`.
   - otherwise → `Errf(CodeResourceDenied, "the portal refused this request")`.

**Tests:** `TestData403IsResourceDenied` (state stays connected), `TestData403WithDeadSession` (→ `CodeNotConnected`; state `not_connected` / `expired`; session row gone; queued jobs failed), `TestData403LivenessUnavailable` (→ `CodeUpstream`; still connected), `TestLivenessUpdatesExpiryNotRefreshedAt`, `TestIdentity403DeadSession` (`current-user` answers 403 and `token-info` 401 → `CodeNotConnected`).

**Accept:** `go test -race -count=1 ./tara/`

## E3-T14. Refresh

**Goal:** sessions are refreshed before they expire; failures back off; nothing spins.

**Files:** `tara/refresh.go`, `tara/refresh_test.go`, `tara/worker.go` (`next`, two new cases in the `switch`), `tara/execute.go` (step 3), `tara/execute_test.go`.

**Do**
1. `backoff(prev time.Duration) time.Duration`: `RetryMin` when `prev == 0`, else `min(2*prev, RetryMax)`.
2. `func (c *Core) refresh(s *svc, sess *session, gen uint64)` (called by the worker, mutex not held):
   - `ctx` = `context.WithTimeout(c.workCtx, RequestTimeout)`. `exp, err := def.Refresh(ctx, cl)`.
   - Success **and** `exp` is later than `now + RefreshReserve`: `publish` → `sess.setExpiry(exp, now)`; `sess.refreshedAt = now`; `lastErr = ""`; `refreshRetryAt = time.Time{}`; `refreshBackoff = 0`; `expiryDirty = true`.
   - Success with an expiry that is not later than `now + RefreshReserve`: the portal did not really extend the session. Treat it as "any other error" below.
   - `ErrExpired` or `ErrMaybeExpired`: `expired, _ := confirmExpiry(...)`. Expired → done. Not expired → **the refresh is still unconfirmed**: schedule a retry (below).
   - Any other error: schedule a retry.
   - "Schedule a retry": `publish` → `refreshBackoff = backoff(refreshBackoff)`; `refreshRetryAt = now + refreshBackoff`; `lastErr = CodeUpstream`. A session is never expired by this path.
   - In every case, last: `c.persist(s, sess, gen)`.
3. `next`, complete version. Under `s.mu`, in this order:
   1. `closing && running == nil` → `failPending`, `actExit`.
   2. `state == StateRecovering && needRecover && !now.Before(recoverRetryAt)` → `actRecover` (E3-T15).
   3. `sess != nil`, a dirty flag is set, and `!now.Before(persistRetryAt)` → `actPersist`. The worker's case for it calls `c.persist(s, sess, gen)`.
   4. `state == StateConnected`, `!now.Before(sess.nextRefreshAt)` and `!now.Before(refreshRetryAt)` → `actRefresh`.
   5. `state == StateConnected && needDiscover` → `actDiscover` (E3-T20; until then clear the flag and continue).
   6. `state == StateConnected && len(pending) > 0` → `actJob`.
   7. Otherwise `actWait`. The wait is the time until the earliest of these that lies in the future: `sess.nextRefreshAt` and `refreshRetryAt` (when connected; if both apply, the later of the two, because a refresh needs both to have passed); `recoverRetryAt` (when recovering); `persistRetryAt` (when a dirty flag is set). If none applies, wait until woken. **Check before returning: an `actWait` never comes with a condition of steps 2 to 6 that is already true** — that would spin.
4. `execute` step 3: when `remaining < MinOpBudget`: lock `s.mu`, copy `s.refreshRetryAt` into a local variable, unlock (fields of `s` are never read without the mutex); if `now` is not before that copy, call `refresh` once. Then lock `s.mu` and check again that the state is `StateConnected`, `s.gen == gen` and `s.sess == sess` (the refresh may have found the session dead, or the service may have been disabled); if not → reject with `CodeNotConnected` "session expired". Unlock, take a fresh `now := c.clock.Now()`, recompute `remaining`, and only then reject with `CodeTimeout` if it is still too small.

**Tests** — use only the three clock patterns of E3-T3. A helper `refreshCount()` counts `/sso/refresh` in `p.Requests()`.
- `TestRefreshBeforeExpiry`: TTL 15 min; `Never(refreshCount() > 0)` with the clock frozen; then `AdvanceUntil(t, time.Minute, refreshCount() == 1)`; the clock has then advanced at least 10 min; `Status.ExpiresAt` moved.
- `TestRefreshKeepsSessionAlive`: `AdvanceUntil(t, time.Minute, refreshCount() >= 6)`; the state is `connected` all the time.
- `TestRefreshFailureBacksOff`: `FailAlways("GET", "/sso/refresh", 502, "")` → connected, `LastError == CodeUpstream`. Six times: `AdvanceUntil(t, time.Second, <refreshCount grew>)`, then read `s.refreshBackoff` under `s.mu`: the values are 5 s, 10 s, 20 s, 40 s, 60 s, 60 s.
- `TestBackoffFunction`: `backoff(0)`, `backoff(5s)` … `backoff(60s)`.
- `TestShortLifetimeDoesNotSpin`: `SetTTL(4 * time.Minute)` (shorter than `RefreshMargin`) → with the clock frozen after one refresh, `Never(<refreshCount grew>)`; operations still run.
- `TestRefreshNotExtendingIsFailure`: `SetTTL(30 * time.Second)` → `s.refreshBackoff` is non-zero after the attempt.
- `TestRefreshRecovers`: `ClearFailures` → next attempt succeeds; `LastError == ""`.
- `TestRefresh401DeadSession`: `Expire` → `not_connected` / `expired`.
- `TestRefresh403AliveIsRetried`: `FailNext("GET", "/sso/refresh", 403, "")` with a live session → still connected; `s.refreshRetryAt` is set; `Never(<a second refresh request>)` with the clock frozen.
- `TestRefreshTransportError`: `TransportErrorNext` → retried, session kept.
- `TestRefreshStoreFailureKeepsSession`: make `UpdateExpiry` fail (close the store) → in memory the new expiry is used; `expiryDirty` set; `persistRetryAt` set.
- `TestNoSpin`: in `refresh_test.go` define `countingClock`, a `Clock` that wraps the fake clock and counts `After` calls in an `atomic.Int64`; build the core with it. With a refresh permanently failing and the clock frozen, the count grows by at most 3 in 100 ms of real time. No production code is changed for this test.
- `TestRunRefreshesWhenBudgetShort`.
- `TestBudgetTooSmallAfterFailedRefresh`: the attempted refresh fails → `CodeTimeout`.
- `TestBudgetRefreshFindsDeadSession`: the session is expired on the portal → the `Run` is rejected with `CodeNotConnected`, not `CodeTimeout`.

**Accept:** `go test -race -count=1 ./tara/`

## E3-T15. Recovery and time jumps

**Goal:** stored sessions come back after a restart without blocking start-up; a suspend is noticed.

**Files:** `tara/recovery.go`, `tara/recovery_test.go`, `tara/core.go` (`Start`), `tara/worker.go`.

**Do**
1. In `Start`, for an enabled service:
   - `store.LoadSession` → `ErrNotFound`: `StateNotConnected`, reason `"never"` if there is no stored principal, else `"expired"`.
   - `errors.Is(err, store.ErrCorrupt)` (the stored row cannot be decoded), or the session loads but `store.LoadPrincipal` returns `ErrNotFound`: `store.DeleteSession`, `StateNotConnected` / `"unreadable"`.
   - Any other error from the store: `Start` returns it. The daemon does not start on a database it cannot read; nothing is deleted.
   - `ExpiresAt <= now`: `store.DeleteSession`, `StateNotConnected` / `"expired"`. No request is sent.
   - Otherwise: build the `session` (`setExpiry`, `unsettledSince`), `gen++`, `state = StateRecovering`, `needRecover = true`.
   `Start` never waits for a portal. The stored principal has only an id and a name; give the `Actor` `Kind: "person"` and an empty relation until discovery refreshes it.
2. `actRecover` → `func (c *Core) recover(s *svc, sess *session, gen uint64)`: `def.Liveness` with a `RequestTimeout` context.
   - Success: `publish` → `sess.setExpiry(exp, now)`, `expiryDirty = true`, `state = StateConnected`, `needRecover = false`, `needDiscover = true`, retry fields cleared, `lastErr = ""`.
   - `ErrExpired`: `expire(s, gen, "expired")`.
   - Any other error: if `!now.Before(sess.expiresAt)` → `expire(s, gen, "expired")` (the stored expiry has passed; nothing is left to recover). Otherwise `publish` → `recoverBackoff = backoff(recoverBackoff)`; `recoverRetryAt = now + recoverBackoff`, or `sess.expiresAt` if that is earlier (compare with `Before`; the built-in `min` does not work on `time.Time`); `lastErr = CodeUpstream`. The session is kept.
   - In every case, last: `c.persist(s, sess, gen)`.
3. Time jump, in the worker loop, **only for a timed wait** (`wait > 0`) that was entered in `StateConnected`: remember `before := c.clock.Now()` and the generation. After waking: `gap := c.clock.Now().Sub(before)`. If `gap > wait + TimeJump`, then under `s.mu`, if `state == StateConnected` and the generation is still the same: `state = StateRecovering`; `needRecover = true`; `recoverRetryAt = time.Time{}`. Because `Clock.Now()` has no monotonic reading, the gap includes time the machine was suspended. An untimed wait proves nothing and is never checked: a connected session always has a timed wait (its next refresh).
4. While `StateRecovering`: `Run` answers `CodeNotConnected` "recovering" (already so), and `next` returns neither `actRefresh` nor `actJob`.

**Tests** (each seeds a store, then builds a new `Core` on it: a restart)
- `TestRecoverLiveSession`: → connected; then a `Run` as the principal works although the fake's subject was left on a child.
- `TestRecoverExpiredByClock`: no request sent.
- `TestRecoverDeadOnPortal`, `TestRecoverUnreadable` (write a broken `cookies` value with a raw SQL statement), `TestRecoverSessionWithoutPrincipal`.
- `TestStartFailsOnStoreError`: closed store → `Start` returns an error.
- `TestRecoverTransportErrorKeepsSession`: `FailNext` 502 on `token-info` → still recovering; `AdvanceUntil(t, time.Second, <connected>)`.
- `TestRecoverRetriesUntilStoredExpiry`: `FailAlways` → `AdvanceUntil(t, time.Minute, <not_connected / expired>)`.
- `TestNoTimeJumpAfterIdle`: a service sits in `not_connected` while the clock advances 1 hour; then log in (`adoptSession`) → the new session is `connected` and is not sent to recovery.
- `TestStartDoesNotBlock`: `Hold("GET", "/sso/token-info")`; `Start` returns within 100 ms of real time; the state is `recovering`.
- `TestDisableDuringRecovery`: `Hold`, `Disable`, release → state stays `disabled`; no session row.
- `TestTimeJumpTriggersRecovery`: connected; `Advance(1 * time.Hour)` in one step → the worker re-checks; the fake's session has expired → `not_connected` / `expired`.
- `TestUnsettledSurvivesRestart`.

**Accept:** `go test -race -count=1 ./tara/`

## E3-T16. Fake portal: login side

**Goal:** fake TARA and GovSSO so the login flow can be tested end to end.

**Files:** `testutil/fakeportal/login.go`, `testutil/fakeportal/login_test.go`, `testutil/fakeportal/portal.go` (route `tara.test` and `govsso.test`).

**Do**
1. Controls:
   ```go
   func (p *Portal) LoginAs(id string)     // who is authenticated when the login is confirmed
   func (p *Portal) Confirm()              // the user confirmed on the phone
   func (p *Portal) FailLogin(msg string)  // the next poll answers {"status":"ERROR","error":"X","message":msg}
   func (p *Portal) LastSession() string   // cookie value of the session created by the last completed login
   func (p *Portal) SetLoginDetour(url string) // /sso/login redirects to this URL instead of GovSSO
   ```
2. Routes:

   | Host | Request | Behaviour |
   | --- | --- | --- |
   | portal | `GET /sso/login` | 302 to `https://govsso.test/oauth2/auth?login_challenge=<random>` (or the detour) |
   | govsso | `GET /oauth2/auth` | set cookie `__Host-AUTH`; 302 to `https://tara.test/auth/init?login_challenge=<same>` |
   | tara | `GET /auth/init` | set cookie `SESSION`; 200 HTML containing `<form id="sidQrCodeForm" method="post"><input type="hidden" name="_csrf" value="<csrf>"/></form>` |
   | tara | `POST /auth/sid/qr-code/init` | needs the `SESSION` cookie and a matching `_csrf` form value, else 403. 200, body `{}` |
   | tara | `GET /auth/sid/qr-code/poll` | needs `Referer: https://tara.test/auth/sid/qr-code/init` and `X-Requested-With: XMLHttpRequest`, else 200 with an HTML body. First poll: `{"status":"PENDING","deviceLink":null}`. Later polls: `{"status":"PENDING","deviceLink":"https://smart-id.com/device-link/?sessionToken=<tok>&authCode=<n>"}` with a different `authCode` every time. After `Confirm()`: `{"status":"COMPLETED"}` |
   | tara | `POST /auth/sid/qr-code/poll` | 403, and the attempt is dead: every later poll returns an HTML body |
   | tara | `POST /auth/mid/init` | form `_csrf`, `telephone_number`, `id_code`; 200 HTML containing `Kontrollkood: 4321` |
   | tara | `GET /auth/mid/poll` | Referer `https://tara.test/auth/mid/init`; `{"name":"PENDING"}`, then `{"name":"COMPLETED"}` after `Confirm()` |
   | tara | `POST /auth/accept` | `_csrf` must match; before `Confirm()`: 403. Else 302 to `https://govsso.test/oauth2/callback?code=<c>` |
   | govsso | `GET /oauth2/callback` | 302 to `https://portal.test/sso/callback?code=<c>` |
   | portal | `GET /sso/callback` | create a session for the `LoginAs` person; set `__Host-SESSION`; 302 to `/toolaud/et/` |
   | portal | `GET /toolaud/et/` | 200 `<html>shell</html>` |

**Tests:** `TestLoginChainHappyPath` (walk it with an `http.Client` that uses `p.Transport()`, a standard cookie jar and follows redirects; end with a working `__Host-SESSION`), `TestFirstPollHasNullLink`, `TestLinkRotates`, `TestPollWithoutRefererGetsHTML`, `TestPostPollKillsAttempt`, `TestAcceptBeforeConfirm`, `TestMobileID`, `TestLoginDetour`.

**Accept:** `go test -race -count=1 ./testutil/fakeportal/`

## E3-T17. Login: attempts, the chain to TARA, QR polling

**Goal:** `BeginLogin`, `Login`, `CancelLogin`, and the flow up to the moment TARA reports `COMPLETED`.

**Files:** `tara/login.go`, `tara/login_chain.go`, `tara/login_test.go`, `tara/core.go` (remove three stubs; `Disable` already cancels the attempt).

Reference (read from history, the files are no longer in the tree): `git show 52c62b3:mvp/internal/tara/flow.go` and the bottom of `git show 52c62b3:mvp/internal/tara/client.go`. Copy the expressions `formCSRFRe`, `metaCSRFRe`, `anyCSRFRe`, `controlCodeRe` and the function `extractCSRF` verbatim into `tara/login_chain.go`.

**Do**
1. `BeginLogin(service, opt)`, everything under `s.mu`:
   - `closing` → `CodeNotConnected`. State must be `StateNotConnected` or `StateLoggingIn`, else `Errf(CodeBadRequest, "service is not waiting for a login")`.
   - `opt.Method` must be one of the two constants; in this task `LoginMobileID` returns `Errf(CodeBadRequest, "mobile-id is not available yet")` (E3-T19).
   - If `s.login != nil`: call its `cancel`.
   - Create the attempt: random `id`; `gen: s.gen`; `ctx, cancel := context.WithCancel(c.workCtx)`; `view = LoginView{AttemptID: id, Method: opt.Method, State: "pending"}`. `s.login = attempt`; `state = StateLoggingIn`.
   - `deadline := c.clock.Now().Add(LoginTimeout)` — the whole attempt, from this moment to publication, must finish before it.
   - Build the value that carries one attempt's work:
     ```go
     type loginRun struct {
     	c        *Core
     	s        *svc
     	a        *loginAttempt
     	jar      *Jar
     	httpc    *http.Client
     	deadline time.Time
     }
     ```
   - `c.wg.Add(1)`; `go l.run(ctx, opt)`. Return `id`. ("`runLogin`" below means this method.)
2. Two helpers; every change made by a login goroutine goes through them:
   ```go
   // loginUpdate runs fn under s.mu if all of these hold: !s.closing,
   // s.state == StateLoggingIn, s.login == a, s.gen == a.gen.
   func (c *Core) loginUpdate(s *svc, a *loginAttempt, fn func()) bool
   // loginFail marks the attempt failed with one of the fixed messages.
   func (c *Core) loginFail(s *svc, a *loginAttempt, msg string)
   ```
   `loginFail` uses `loginUpdate` to set `view.State = "failed"`, `view.Error = msg`, `state = StateNotConnected`. It does not lock `s.mu` itself.
3. `Login(service)` returns a copy of the view (zero value when `s.login == nil`). `CancelLogin(service)`: under `s.mu`, only if `state == StateLoggingIn` and `s.login != nil`: `cancel()`, `login = nil`, `state = StateNotConnected`. In any other state it does nothing.
4. The fixed messages (constants): `"could not reach the login page"`, `"the login chain left the allowed hosts"`, `"the login page was not understood"`, `"the login was rejected"`, `"the TARA session expired"`, `"the login timed out"`, `"the login could not be completed"`, `"could not save the session"`.
5. `runLogin` (`defer c.wg.Done()`), with its **own** `Jar` and `*http.Client` (redirects off, the core's transport, `RequestTimeout`). It never touches `s.sess`.
   0. One function sends every request of the login: `func (l *loginRun) do(req *http.Request) (*http.Response, error)`. Before sending it checks, in this order: `allowedHop(req.URL)` — otherwise the request is **not sent** and the attempt fails with "the login chain left the allowed hosts"; `c.clock.Now()` is before `deadline` — otherwise fail with "the login timed out". No request of the login is made any other way. This covers the first URL from `LoginStart()` and the `Location` of the accept step too.
   1. `follow(ctx, startURL)`: GET; while the answer is 3xx: read `Location`, resolve it against the current URL, GET it; at most `MaxLoginHops`. `allowedHop(u)`: scheme `https` (or `http` when `AllowInsecureHTTP`), and `u.Hostname()` equals one of: the service origin's host name, an entry of `def.LoginHosts()`, the host name of `TARABase`, `GovSSOHost`.
   2. The chain must end on the TARA host with status 200. `extractCSRF`; empty → fail.
   3. `POST <tara>/auth/sid/qr-code/init`, form `_csrf=<csrf>&remember=on`, headers `Content-Type: application/x-www-form-urlencoded`, `Accept: application/json, text/plain, */*`, `X-Requested-With: XMLHttpRequest`, `Origin: <tara origin>`, `Referer: <tara>/auth/init`. Status ≥ 400 → fail.
   4. Poll loop. Each round: `select` on `ctx.Done()` (return silently: the attempt was cancelled or replaced) and `c.clock.After(LoginPoll)`. After waking, first compare `c.clock.Now()` with `deadline`: if it has passed, fail "the login timed out"; only otherwise poll. (There is no separate deadline timer: two timers that are ready at once would make the outcome random.)
      A poll is a **GET** — never a POST — to `<tara>/auth/sid/qr-code/poll`, adding `?sessionToken=<token>` once a device link has been seen (the token is the `sessionToken` query parameter of that link), with `Referer: <tara>/auth/sid/qr-code/init`, `Accept: application/json, text/plain, */*`, `X-Requested-With: XMLHttpRequest`.
      - Body starting with `<` after trimming → fail "the TARA session expired".
      - Parse `{"status","deviceLink","error","message"}`. Invalid JSON → fail "not understood".
      - Non-empty `deviceLink` → `loginUpdate` sets `view.DeviceLink`.
      - Non-empty `error` → fail "the login was rejected". The `message` is not used.
      - `PENDING` or empty → next round. `COMPLETED` → `loginUpdate` sets `view.State = "verifying"`, then call `l.finishLogin(ctx, csrf)`. Anything else → fail "not understood".
6. In this task `func (l *loginRun) finishLogin(ctx context.Context, csrf string)` is a stub that calls `loginFail(l.s, l.a, "the login could not be completed")`.

**Tests** — to make polls happen, tests use `p.Clock.AdvanceUntil(t, LoginPoll, cond)`.
- `TestBeginSetsPendingSynchronously`: right after `BeginLogin` returns, `Login()` has the id, the method and state `pending`.
- `TestBeginRequiresState`: connected → `CodeBadRequest`.
- `TestDeviceLinkAppearsAndRotates`.
- `TestLoginNeverPostsPoll`: inspect the fake's log.
- `TestLoginCompletesPolling`: `Confirm()` → the view ends `failed` with "could not be completed" (the stub of this task; E3-T18 replaces this test).
- `TestLoginTimeout`: `Advance(LoginTimeout + time.Second)` in one step, then `AdvanceUntil(t, LoginPoll, <view failed>)` → "the login timed out"; state `not_connected`.
- `TestLoginStartURLChecked`: a test service whose `LoginStart()` is `https://evil.test/x` → failed; no request to `evil.test`.
- `TestLoginRejected`: `FailLogin("SECRET")` → `failed`; `view.Error` does not contain `SECRET`.
- `TestSecondBeginCancelsFirst`: the first goroutine ends; its later updates change nothing; the view shows the second id.
- `TestCancelLogin`, `TestCancelLoginWhenConnectedDoesNothing`.
- `TestDisableDuringLogin`: state `disabled`; the goroutine ends (`Close` returns).
- `TestLoginChainLeavesAllowedHosts`: `SetLoginDetour("https://evil.test/x")` → failed with the fixed message; the fake recorded **no** request to `evil.test`.
- `TestLoginHopLimit`.
- `TestCloseCancelsLogin`.

**Accept:** `go test -race -count=1 ./tara/`

**Do not** implement Web2App (`ModeLink` in the MVP). Do not put text from TARA into `view.Error`.

## E3-T18. Login: completion and publication

**Goal:** from `COMPLETED` to a stored, connected session.

**Files:** `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/login.go` (remove the stub), `tara/login_test.go` (delete `TestLoginCompletesPolling`).

**Do** — `func (l *loginRun) finishLogin(ctx context.Context, csrf string)`; every request goes through `l.do`, the deadline is `l.deadline`, and `s`, `a`, `jar` below are `l.s`, `l.a`, `l.jar`:
1. `POST <tara>/auth/accept` with `_csrf` (headers as for the init POST). If the answer is 3xx: `follow` from its `Location`. If it is a 200 whose body holds a CSRF different from the one sent: post once more with the new one, then follow. Status ≥ 400 → fail "could not be completed".
2. The chain must end on the service origin's host name with a status below 400; otherwise fail.
3. `jar.KeepOnly(<service origin host name>)`. Build a `session` with `newSession(0, DefaultUserAgent, jar.Snapshot(), ...)` (`gen` is set at publication).
4. `principal, exp, err := s.def.CompleteLogin(ctx, <service-mode client on that session>)`, with a `RequestTimeout` context. Error → fail "could not be completed". If `c.clock.Now()` is past the attempt's deadline, or `exp` is not later than `now + RefreshReserve` → fail likewise.
5. `sess.setExpiry(exp, now)`; `sess.refreshedAt = now`.
6. Publish with `loginUpdate` — the whole of this runs inside its `fn`, under `s.mu`:
   - `store.SaveLogin(store.Principal{...}, store.Session{Service, UserAgent: sess.userAgent, Cookies: sess.jar.Snapshot(), ExpiresAt, RefreshedAt: now, CreatedAt: now, UnsettledSince: 0})`. On error: `view.State = "failed"`, `view.Error = "could not save the session"`, `state = StateNotConnected`; return.
   - `s.gen++`; `sess.gen = s.gen`; `s.sess = sess`; `sess.jar.ClearDirty()`; `s.principal = &principal`; `state = StateConnected`; `reason = ""`; `lastErr = ""`; all retry times and dirty flags zero; `needDiscover = true`; `view.State = "done"`.
7. If `loginUpdate` returned false (the attempt was replaced or cancelled, the service was disabled, or the daemon is shutting down): drop everything; nothing was stored.
8. After `loginUpdate`: `signal`.

**Tests**
- `TestLoginHappyPath`: `BeginLogin`, polls, `Confirm()` → connected; the principal is the `LoginAs` person; the stored session has exactly one cookie, `__Host-SESSION` for `portal.test`; a `Run` works; `Status.ExpiresAt` is set.
- `TestLoginPassesThroughVerifying`: `Hold("POST", "/auth/accept")`; `Eventually` the view is `verifying`; release; `Eventually` it is `done`.
- `TestLoginRefreshIsScheduled`: after the login, `AdvanceUntil(t, time.Minute, <a refresh request>)` (the worker was woken).
- `TestCloseDuringCompletion`: hold the accept, call `Close` in a goroutine, release → no session row in the store.
- `TestLateCompletionOfReplacedAttempt`: `Hold("POST", "/auth/accept")` on the first attempt; begin a second; release → the first does not publish; no session is stored until the second completes.
- `TestDisableBeforePublish`: hold the accept, `Disable`, release → `disabled`, no session row.
- `TestSaveFailure`: close the store before confirming → view `failed` / "could not save the session"; state `not_connected`.
- `TestCompleteLoginFailure`: `FailAlways("GET", "/api/auth/current-user", 500, "")` → failed; nothing stored.
- `TestLoginAsDifferentPerson`: connect as `P1`, disable, enable, connect as `P2` → the principal row is `P2`.

**Accept:** `go test -race -count=1 ./tara/`

**Do not** keep TARA or GovSSO cookies after step 3.

## E3-T19. Login: Mobile-ID

**Files:** `tara/login_mid.go`, `tara/login_mid_test.go`, `tara/login.go`.

**Do**
1. `BeginLogin` accepts `LoginMobileID` when `Phone` and `IDCode` are both non-empty; otherwise `Errf(CodeBadRequest, "phone number and personal code are required")`.
2. In `runLogin`, step 5.3 for Mobile-ID: `POST <tara>/auth/mid/init`, form `_csrf`, `telephone_number`, `id_code`, same headers. Read the control code with `controlCodeRe` and set `view.ControlCode`. If the body holds a new CSRF, use it from now on.
3. Polling for Mobile-ID: GET `<tara>/auth/mid/poll`, `Referer: <tara>/auth/mid/init`. The answer is `{"name","status","error","message"}`; the status is `name`, or `status` when `name` is empty. The rest is as for QR.
4. The phone number and the personal code exist only in the `runLogin` call's arguments. They are not stored in `loginAttempt`, not logged, not put into the view.

**Tests:** `TestMobileIDHappyPath` (`ControlCode == "4321"`, ends connected), `TestMobileIDNeedsPhoneAndCode`, `TestMobileIDPollUsesGET`, `TestMobileIDSecretsNotKept` (the phone number does not appear in `Login()`, and `fmt.Sprintf("%+v", attempt)` does not contain it).

**Accept:** `go test -race -count=1 ./tara/`

## E3-T20. Actors

**Goal:** the cached list of identities per principal.

**Files:** `tara/actors.go`, `tara/actors_test.go`, `tara/worker.go` (`actDiscover`), `tara/core.go` (remove two stubs).

**Do**
1. The worker's case for `actDiscover`: the snapshot taken together with `next` (E3-T8) holds `sess`, `gen`, `principal` and the waiters. Then `err := c.discover(...)`, then send `err` to every taken channel. A caller of `Rediscover` therefore gets its answer only after the discovery it asked for has finished.
   `func (c *Core) discover(s *svc, sess *session, gen uint64, principal Actor, reset bool) error` — `reset` is true when a `Rediscover` caller was waiting:
   1. If `s.ident == nil` → return nil.
   2. The same budget rule as an operation (`execute` step 3, including the refresh attempt and reading `s.refreshRetryAt` under the mutex); too little time → return `CodeTimeout`. `ctx, cancel := context.WithTimeout(c.workCtx, remaining)`.
   3. If `reset`: `publish(gen, ...)` → set every cached `"no"` of this principal to `"unknown"`.
   4. `ensureSubject(ctx, ..., principal.ID)`, then `list, err := s.ident.ListActors(...)`.
   5. On an error from step 4: an expiry sentinel goes to `confirmExpiry` exactly as in `execute` step 7; then `publish(gen, ...)` → `lastErr = <the code>`.
   6. On success: map to `store.ActorRow` with `Switchable: "unknown"`, except the principal's own row: `"yes"`; `publish(gen, ...)` → `store.ReplaceActors(service, principal.ID, rows)`, and `s.principal` gets the kind and relation of the principal's entry.
   7. Last, in every case: `c.persist(s, sess, gen)`. Return the error of step 4 or 6, shaped like an operation's error.
2. `needDiscover` is set after login (E3-T18) and after recovery (E3-T15).
3. `Actors(service)`: for the current principal, `store.ListActors` converted to `[]KnownActor`. No principal → empty list, nil error. A service without `IdentityService` → one entry: the principal with `SwitchYes`.
4. `Rediscover(ctx, service)`: under `s.mu`: the state must be `StateConnected` and `!closing`, else `CodeNotConnected`; create `ch := make(chan error, 1)`, append it to `discoverWaiters`, set `needDiscover = true`. **Unlock `s.mu`.** Only then `signal` and wait for `ch` (return what it delivers) or for `ctx` (`CodeTimeout`; the channel stays in the list and is simply never read — it has capacity 1, so the worker's send does not block). `Disable`, `expire` and `Close` already answer the waiters.

**Tests:** `TestDiscoveryAfterLogin` (principal + two children), `TestDiscoveryAfterRecovery`, `TestDiscoveryRunsAsPrincipal` (the fake's subject was a child: the list still holds the children, not the parents), `TestKnownNoSurvivesDiscovery`, `TestRediscoverResetsNo`, `TestRediscoverNotConnected`, `TestActorsWithoutIdentityService`, `TestDiscoveryFailureKeepsState` (still connected; `LastError` set), `TestRediscoverWaitsForCompletion` (`Hold` the representatives request: `Rediscover` has not returned; release: it returns nil and the list is stored), `TestRediscoverFailsOnDisable`, `TestDiscoveryOnDeadSession` (`Expire` first → `not_connected` / `expired`), `TestStaleDiscoveryWritesNothing` (hold the request, `Disable`, release → the actor table is unchanged).

**Accept:** `go test -race -count=1 ./tara/`

## E3-T21. (Optional; SENIOR writes it after E0-T1) Self-verifying reads

Only if E0-T1 shows that data endpoints refuse a mismatched `x-upp-personal-code`. Until SENIOR has written this task, do not attempt it.

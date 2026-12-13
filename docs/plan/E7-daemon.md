# E7. Daemon, packaging, cutover

T1 to T5 are for the CODER. T6 and T7 are done by SENIOR with the HUMAN: they touch the running system and the real portal. T8 comes last, after the HUMAN has signed off the cutover.

The "MVP" in T6 and T7 is the **installed** old binary and its `tara-keepalive` service, which keep running until the cutover; its source is no longer in this repository.

Order: T1, T2, T3, T4, T5, T6, T7, T8.

## E7-T1. Configuration and listeners

**Files:** `daemon/config.go`, `daemon/listen.go`, `daemon/config_test.go`. Delete `daemon/doc.go` after moving its comment.

**Do**
1. `Config`, `Info` (contracts section 12), `func DefaultStateDir() (string, error)` and `func (c Config) withDefaults() (Config, error)`. The state directory default is `os.Getenv("XDG_STATE_HOME")`, else `os.UserHomeDir()` + `/.local/state`, then `/tara-brokerd`.
2. `func checkListenAddr(addr string) error`: `net.SplitHostPort`; the host must parse with `netip.ParseAddr` and must be either a loopback address (`IsLoopback()`) or a Tailscale address (inside `100.64.0.0/10` or `fd7a:115c:a1e0::/48`). Everything else — an empty host, a host name, `0.0.0.0`, `::`, a LAN or public address — is rejected with "listen address must be a loopback or Tailscale IP address". The daemon has no TLS and must not be reachable from anywhere else.
3. `func listen(cfg Config) (mcpLn, dashLn net.Listener, err error)`: check both addresses, then `net.Listen("tcp", ...)` twice; if the second fails, close the first.
4. `func allowedHosts(ln net.Listener, extra []string) []string`: the listener's actual address (`ln.Addr().String()`), `localhost:<port>`, and every entry of `extra`.

**Tests:** `TestDefaults`, `TestRejectsWildcard` (`0.0.0.0:1`, `[::]:1`, `:8787`, `localhost:8787`), `TestRejectsLANAndPublic` (`192.168.1.5:1`, `8.8.8.8:1`), `TestAcceptsLoopback`, `TestAcceptsTailscale` (`100.101.102.103:1`, `[fd7a:115c:a1e0::1]:1`), `TestListenClosesFirstOnFailure`, `TestAllowedHosts`.

**Accept:** `go test -race -count=1 ./daemon/`

## E7-T2. `daemon.Run`: start and stop

**Goal:** one function that starts everything in the right order and stops it in the right order.

**Files:** `daemon/daemon.go`, `daemon/daemon_test.go`.

**Do**
1. Dependencies are injected through a private struct, so tests need no package-level variables:
   ```go
   type deps struct {
   	services func() []service.Provider // production: health.New(health.Options{})
   	core     func(o *tara.Options)     // lets tests set the fake clock, transport, TARA addresses
   	clock    tara.Clock
   }
   func Run(ctx context.Context, cfg Config, ready func(Info)) error {
   	return run(ctx, cfg, ready, productionDeps())
   }
   func run(ctx context.Context, cfg Config, ready func(Info), d deps) error
   ```
2. `run` does exactly this, in this order:
   1. `cfg.withDefaults()`.
   2. `store.Open(cfg.StateDir)`. `store.ErrLocked` is returned as is.
   3. `store.AuditInterruptPending(now)`.
   4. `listen(cfg)`. On failure close the store and return the error.
   5. `tara.New(...)` — its `Services` are built from the providers element by element (`[]service.Provider` cannot be converted to `[]tara.Service` in one step). Then `core.Start()` — an error is a start-up failure; otherwise it returns at once and recovery continues in the background.
   6. `router.New` with `Broker: core`, `dashboard.New` with `Broker: core`. Mount the router's handler at `/mcp` on the MCP listener and the dashboard's at `/` on the dashboard listener. Each listener gets its own `http.Server` with `ReadHeaderTimeout: 10 * time.Second` and a `BaseContext` that returns `httpCtx`, a context that `run` can cancel. Both handlers are wrapped in a middleware that counts running handlers in a `sync.WaitGroup`.
   Cleanup on a start-up failure: keep a list of cleanup functions, append one after each step that opened something (store, each listener, core), and on any error in steps 3 to 6 run the list in reverse order before returning.
   7. Start both servers in goroutines. Call `ready(Info{MCPURL: "http://<addr>/mcp", DashboardURL: "http://<addr>/"})`.
   8. Start housekeeping (E7-T3; in this task an empty goroutine that waits for its stop signal).
   9. Wait for the first of: `ctx.Done()`; a fatal error from either server; the housekeeping goroutine reporting that the store is dead.
   10. Shutdown:
       1. Start `core.Close()` in a goroutine: it stops admission, fails queued operations, cancels logins and waits for running operations.
       2. At the same time call `Shutdown` on both HTTP servers with a context of `tara.ShutdownGrace + 5 s`: handlers that are waiting for a running operation finish as it finishes.
       3. Wait for all three. `Shutdown` may return because its time ran out while handlers still run: therefore cancel `httpCtx`, call `Close()` on both servers, and wait for the handler `WaitGroup`. Only when no handler is left may the store be closed.
       4. Stop housekeeping and wait for it.
       5. `store.Close()` — last.
3. A failure in steps 1 to 6 is a start-up error: `run` returns it and `ready` is never called. After `ready`, `run` returns nil when `ctx` ended, and the error otherwise.

**Tests** (fake services built on `fakeportal`, `AllowInsecureHTTP`, addresses `127.0.0.1:0`)
- `TestRunStartsAndStops`: `ready` gets two URLs that answer (dashboard `GET /`: 503 "No admin password"; MCP `POST /mcp` without a token: 401); cancel → `run` returns nil within 5 s.
- `TestStartupFailureCleansUp`: make `dashboard.New` fail (empty `Hosts` through a test `deps` hook) → both ports are free again and the store can be opened.
- `TestSecondInstanceFails`: a second `run` on the same state directory returns `store.ErrLocked`; its `ready` is never called.
- `TestReadyBeforeRecoveryFinishes`: seed a stored session; `Hold` the fake's `token-info`; `ready` is called while `Status` is `recovering`.
- `TestPortInUse`: occupy the MCP port first → error; afterwards `store.Open` on the directory succeeds (the lock was released).
- `TestPendingAuditInterruptedOnStart`.
- `TestStoreIsClosedLast`: a running operation that writes its audit row during shutdown succeeds.

**Accept:** `go test -race -count=1 ./daemon/`

## E7-T3. Housekeeping

**Files:** `daemon/housekeeping.go`, `daemon/housekeeping_test.go`, `daemon/daemon.go`.

**Do** — one goroutine, driven by `Clock.After`. Keep two absolute times, `nextTrim` and `nextCheck`; each pass waits until the earlier one, does what is due, and moves only the time that fired (creating both timers anew on every pass would let the 5-second one starve the 10-minute one):
1. Every 10 minutes: `store.AuditTrim(now - 90 days, 200000)`, repeated while a call deleted 500 rows.
2. Every 5 seconds: if `store.Dead()` → report to `run`, which shuts down and returns `errors.New("database connection lost")`. Else if `!store.Healthy()` → `store.Ping()`.
3. It stops when told to and never touches the store afterwards.

**Tests:** `TestTrimRuns` (fake clock), `TestPingLeavesFailedState`, `TestDeadStoreStopsDaemon`, `TestStopsCleanly`.

**Accept:** `go test -race -count=1 ./daemon/`

## E7-T4. End-to-end test

**Goal:** prove that the real core, the real router and the real dashboard work together. This is the only test that joins them.

**Files:** `daemon/e2e_test.go`.

**Do** — `TestEndToEnd`, against the fake portal, using `run` with test `deps`:
1. Put an admin password hash into the store before starting (`dashboard.HashPassword`).
2. Over HTTP (every POST carries `Origin: http://<dashboard host>` and the `csrf` field read from the page): log in to the dashboard; enable `health`; begin a Smart-ID login; poll the status endpoint with `Clock.AdvanceUntil` until a QR appears; `Confirm()` on the fake; keep advancing with `AdvanceUntil` until the status is `done`.
3. `Eventually` the services page lists the children (actor discovery has finished). Create a token through the tokens page for the principal; read the token from the response.
4. With the SDK's MCP client: `list_services` shows `health` connected; `describe_service` lists the tools; `call` `health` / `whoami` returns the fake person's name.
5. Create a second token for one child only: `call` as the principal is `denied`; `call` with `as` = the child succeeds and the fake's subject is the child.
6. Disable the service from the dashboard: `call` returns `not_connected`.
7. The audit page shows the calls.

**Accept:** `go test -race -count=1 -run TestEndToEnd ./daemon/`

## E7-T5. The command and the unit

**Files:** `cmd/tara-brokerd/main.go`, `cmd/tara-brokerd/main_test.go`, `deploy/tara-brokerd.service`, `deploy/README.md`. Delete `cmd/tara-brokerd/deps.go`.

**Do**
1. Subcommands, parsed with the standard `flag` package:
   - `tara-brokerd run [flags]` — flags and environment variables of contracts section 12. Runs `daemon.Run` with a context cancelled by `SIGINT` and `SIGTERM`. `ready` prints two lines to standard output: `mcp: <url>` and `dashboard: <url>`. Exit code 0 on a normal stop, 1 on an error. For `store.ErrLocked` print `tara-brokerd is already running on this state directory`.
   - `tara-brokerd admin set-password [--state-dir DIR]` — if standard input is a terminal (`term.IsTerminal(int(os.Stdin.Fd()))`), read the password twice with `term.ReadPassword` and compare; otherwise read one line from standard input. Open the store (this fails with the "already running" message while the daemon runs). Then: `hash, err := dashboard.HashPassword(password)`; on error print it and exit 1; `now := tara.RealClock{}.Now().Unix()`; `store.SetAdminHash(hash, now, &store.AuditRow{Kind: "admin", Agent: "cli", Tool: "set-password", Outcome: "ok", At: now})`. The default state directory comes from `daemon.DefaultStateDir()`.
   - `tara-brokerd version` — prints `tara-brokerd` and the value of a `version` variable (default `dev`, set with `-ldflags`).
   - No arguments, `help`, or an unknown subcommand: usage on standard error, exit code 2.
2. Logging: `slog` text handler to standard error, level from `--log-level` (default `info`).
3. `deploy/tara-brokerd.service`, a systemd **user** unit:
   ```ini
   [Unit]
   Description=tara-brokerd: sessions with Estonian state portals for agents
   After=network-online.target
   Wants=network-online.target

   [Service]
   ExecStart=%h/.local/bin/tara-brokerd run
   Restart=on-failure
   RestartSec=5
   # Environment=TARA_BROKERD_MCP_ADDR=100.x.y.z:8787
   # Environment=TARA_BROKERD_DASHBOARD_ADDR=100.x.y.z:8788
   # Environment=TARA_BROKERD_EXTRA_HOSTS=box.tailnet.ts.net:8787,box.tailnet.ts.net:8788
   NoNewPrivileges=yes
   PrivateTmp=yes
   ProtectSystem=strict
   ReadWritePaths=%h/.local/state/tara-brokerd

   [Install]
   WantedBy=default.target
   ```
4. `deploy/README.md`: build (`go build -o ~/.local/bin/tara-brokerd ./cmd/tara-brokerd`), set the password, install and start the unit (`systemctl --user enable --now`), `loginctl enable-linger` so it survives logout, how to bind to a Tailscale address (and that any other non-loopback address is refused), that a state directory other than the default needs a matching `ReadWritePaths=` in a systemd drop-in, how to point Claude Code and Codex at `http://<addr>/mcp` with a bearer token, where the database is and that copying it copies the sessions.

**Tests:** `TestUsage` (exit code 2), `TestVersion`, `TestSetPasswordFromStdin` (run the built binary with a pipe; then `dashboard.CheckPassword` on the stored hash is true and one audit row exists), `TestSetPasswordWhileRunning` (hold the store open → the command fails with the message), `TestRunRejectsWildcardAddress`.

**Accept:** `go test -race -count=1 ./cmd/... && go build -o /tmp/tara-brokerd ./cmd/tara-brokerd && /tmp/tara-brokerd version && systemd-analyze --user verify deploy/tara-brokerd.service`
(warnings from `systemd-analyze` about the missing binary are acceptable)

**Do not** print the password, its hash or any token. Do not install, enable or start the unit. Do not stop any running service.

---

## E7-T6. Real-portal rehearsal (SENIOR + HUMAN)

Precondition: E0-T2 has shown that two sessions for one person can coexist. If they cannot, a rehearsal login would log the MVP out. In that case do not rehearse beside the MVP: do E7-T7 steps 1 to 4 first (stop the MVP, install, start, log in on the real state directory), then run steps 4 to 10 below on that running daemon, skip step 11, and continue with E7-T7 step 5.

The daemon runs beside the MVP with a separate state directory and makes its **own** login, so the two never share a session.

1. Build the daemon. `tara-brokerd admin set-password --state-dir /tmp/tb-rehearsal`.
2. Run it on localhost with that state directory.
3. HUMAN: open the dashboard in a real browser, enable `health`, connect with Smart-ID. This also verifies that ordinary form posts pass the `Origin` check in that browser.
4. Check: status "Connected"; the actor list is right; the expiry moves after the first refresh (10 minutes).
5. Create a token for the owner only. With an MCP client call `list_services`, `describe_service`, and every `health` tool once. Compare each result with what the portal's own pages show.
6. Create a token for one child only. Verify it cannot act as the owner or the other child, and that `list_services` shows only that child.
7. Restart the daemon. It must come back "Connected" without the phone.
8. Leave it running for 24 hours; it must still be connected.
9. Read the audit page: every call is there, no arguments, no data.
10. Record anything that differs from the fake portal in `docs/measurements.md`; fix the fake first, then the code.
11. Stop the rehearsal daemon and check that it has exited (`pgrep -af tara-brokerd` prints nothing) before the cutover.

## E7-T7. Cutover (HUMAN, with SENIOR)

In this order, and not at the same moment:

1. Stop the MVP's users of the session and keep them from coming back:
   ```
   systemctl --user disable --now tara-keepalive.service
   pkill -f 'tara-broker mcp'      # then remove tara-broker from every agent's MCP configuration
   ```
2. Check that nothing is left: `pgrep -af 'tara-broker '` prints nothing.
3. Install the unit, set the admin password on the real state directory, start the daemon.
4. HUMAN: log in from the dashboard. Do not import the MVP's session file.
5. Issue tokens and configure the agents with the daemon's MCP URL.
6. Watch for one day. The HUMAN signs off. The old state files under `~/.local/state/tara-broker/` are deleted by the HUMAN.

Rollback before step 6: stop the daemon first, wait until it has exited, then start `tara-keepalive.service` again and log in with the MVP. Never run both against one session.

## E7-T8. Final documentation (CODER, after the sign-off)

The old code was already removed from the tree (owner's decision, after E2; last commit with it: `52c62b3`).

**Files:** `README.md`; `HANDOFF.md`; `scripts/check-imports.sh`.

**Do:** update `README.md` so that "Where the project stands" describes the finished service and add install instructions taken from `deploy/README.md`; remove the sections about the old version from `HANDOFF.md`; drop the `mvp/` exceptions from the script.

**Accept:** `go build ./... && go test -race -count=1 ./... && sh scripts/check-imports.sh`

# Handoff

Everything below was verified by running the code against the live portals. If
you change a fact here, change it in `LOG.md` too and say what you measured.

## What this is

A read-only broker for Estonian state portals. One auth provider holds the
TARA/Smart-ID session per service, and one MCP server exposes that session to
agents. Terviseportaal (health) is complete; EMTA (tax) is not.

**This code is a throwaway MVP.** The owner decided on 2026-12-13 to rewrite it
as a singleton daemon; the design and every decision behind it are in
[docs/architecture.md](docs/architecture.md). Read that before changing
anything. What carries over is the measured knowledge (`LOG.md`,
`docs/health-portal.md`, the TARA flow), not this package layout: do not grow
the MVP structure, and do not refactor it into the daemon piece by piece.

```
main.go                  CLI: services | login | wait | status | get | refresh | keepalive | mcp | serve
internal/tara            Smart-ID / TARA device-link flow, cookie jar, session store
internal/health          Terviseportaal API client (typed + raw), act-as
internal/actors          generic "who am I acting for" layer (per-service Source)
internal/mcp             23 stdio MCP tools
internal/serve           self-refreshing QR page on :8099
docs/                    architecture.md (target daemon design), health-portal.md
                         (endpoint map), actors.md (identity model)
LOG.md                   chronological measurements; add an entry per finding
```

## Build, test, run

```sh
go build ./... && go vet ./... && go test ./...   # all green on master
go build -o ~/.hermes/bin/tara-broker .           # the binary the box actually runs
tara-broker services                              # portals + session state
tara-broker refresh health                        # slide the token (15 min TTL)
tara-broker mcp                                   # stdio MCP server
```

State lives in `~/.local/state/tara-broker/` (`0700`, files `0600`):
`session-<service>.json`, `pending-<service>.json`, `actors/<service>.json`,
`snapshots/`. `TARA_BROKER_HOME` overrides it. Nothing secret goes in the repo.

`tara-keepalive.service` (systemd user unit, linger enabled) runs
`keepalive health --every 10m`; it refreshes rather than just pings.

## Current state of the MVP (2026-12-13)

- `health` session logs in with Smart-ID via device link or QR (`login
  --mode link|qr`), poll is GET-only (`?sessionToken=…`; POST → 403 and kills
  the session), then `POST /auth/accept` stores cookies.
- Health session alive and self-renewing; `/api/auth/current-user` →
  `MARI MAASIKAS`, `FULL_ACCESS`.
- 30 portal endpoints mapped in `docs/health-portal.md`, 18 `health_*` tools
  cover them (appointments, referrals, prescriptions, history + per-kind record
  documents, immunizations, work ability/incapacity, dental, certificates,
  profile, overview, benefits).
- Identity: `actors` lists self + three children; `act` switches and remembers
  the choice in `actors/health.json`; `person` on a call switches, reads and
  restores. `MOTHER*`/`FATHER*` entries are listed `switchable:false` because
  the portal answers 404 for them (measured).
- `emta` is registered as a service with no client: `session_status` reports
  `no session`.

## Next: the daemon

Order of work, from `docs/architecture.md`:

1. Two measurements on a live health session: does the portal reset the active
   person by itself (for example on `/sso/refresh`), and does one Smart-ID
   confirmation cover more than one portal. The service contract depends on
   both.
2. Core: TARA flow, in-memory sessions behind a per-service lock, storage, one
   refresh loop, an HTTP client that only lets through GET to the service's
   domains, a single-instance guard that also works on Windows.
3. Service contract and the `health` service (tools, calls as an identity).
4. Router: MCP over HTTP, three meta-tools (list / describe / call), per-agent
   tokens, audit log without response bodies, a stdio proxy command.
5. Dashboard on its own port behind an admin password: status, login, enabling
   services, tokens, audit log. It never starts a login by itself.
6. systemd unit on Linux. Stop `tara-keepalive.service` and every
   `tara-broker mcp` process at the same moment: they share the cookie file
   with the daemon and will break its session.
7. Tray shell for Windows.
8. EMTA, as the first service written against the finished contract.

## Later: EMTA (maasikas.emta.ee)

`authst` is no longer in the login HTML — the page is a JS SPA and the TARA
handoff happens in an XHR the previous session did not decode. Read `LOG.md`
for what was tried. Suggested path:

1. Log in by hand in the CDP browser, capture `Network` during the redirect
   chain into `maasikas.emta.ee` and find the request that carries the token.
2. Replay in `curl` with the recorded cookies before writing Go
   (see the skill `portal-api-brokering`, step 3).
3. Implement it as a service package of the daemon. EMTA's identities are the
   person **and their companies**, selected by registry code; that is the first
   real test of the "run this call as identity X" part of the contract.
4. Add tools, tests, docs and a `LOG.md` entry, then push.

## Conventions that matter

- **Read-only.** No tool submits a form or moves money, ever. In the MVP this
  is a convention; in the daemon the core's HTTP client enforces it.
- **Vendor media types byte for byte.** `application/json` where the portal
  wants `application/vnd.health-portal.…+json;version=…` gives 415; a wrong
  `Accept` gives 406. Copy the observed value into a named const.
- **`x-upp-personal-code` on every `/api/*` call** — without it the portal
  answers 400 with an empty body.
- **Session is server state.** Switching the actor flips every process that
  shares the cookie jar. The MVP guards switches with an in-process mutex and
  restores afterwards, which does not hold across processes — the reason the
  daemon exists.
- **Liveness by status code**, not by "the SPA rendered": the shell returns 200
  for a dead session.
- **Each finding lands as code + test + doc + log**, in English; commit messages
  say what was measured.
- Do not trust `go vet <file>` on a single file (`command-line-arguments`
  errors are an artifact); trust `go build ./...`.

## Open questions

- `digital-registry/*` search answers 400 for every header/param combination
  tried — either a different auth path or an unknown base path.
- Token TTL measured at 15 and at 28–29 minutes on different logins; the reason
  is unknown, so keep the refresh interval well under 15 minutes.
- Does Terviseportaal reset the active person by itself? Not measured. If it
  does, the daemon cannot trust its memory of the current identity and must
  check with the portal before every call.
- Does one Smart-ID confirmation cover several portals, or does every service
  need its own login? Not measured.
- In the MVP `health_switch`, `act` and the per-call `person` overlap. The
  daemon keeps only the per-call form (`as`); see `docs/actors.md`.

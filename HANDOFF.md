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

1. Measurements on a live health session, listed in order under "Risks and
   what is not verified" in the architecture doc. The first one — do data
   endpoints refuse a mismatched `x-upp-personal-code` — decides how the
   daemon makes sure of the identity, so nothing is built before it.
2. `store`: one SQLite database for everything persistent (sessions,
   principals, actors, grants, token hashes, audit). No state in loose files.
   One pinned connection whose exclusive lock is the single-instance guard.
3. Core, service contract and the `health` service together: TARA flow with
   single-flight login and a hop-by-hop host allow-list (TARA, GovSSO, the
   service's hosts), session objects under a per-service mutex, one exclusive
   operation per call with a deadline, background recovery, an HTTP client
   that only lets through endpoints a service declared and follows no
   redirects on data requests. Test the core against a fake portal with a
   server-side subject and delayed switches.
4. Router: MCP over HTTP, three meta-tools (list / describe / call), per-agent
   tokens and grants, two-step audit without response bodies, projected
   results. No stdio proxy for now.
5. Dashboard on its own listener behind an admin password: status, login,
   enabling services, tokens, audit log. It never starts a login by itself.
   Both listeners bind to localhost or the Tailscale address; no TLS.
6. Cutover on Linux, in order: stop `tara-keepalive.service` and every
   `tara-broker mcp` process and keep them from restarting, wait until none
   runs, then start the daemon and log in afresh. Do not run both generations
   against one session.
7. EMTA, as the first service written against the finished contract.

The design was reviewed three times (2026-12-13, two different models); the
accepted findings are folded into the architecture doc and summarised in its
"Review outcome" section.

The daemon is written in this repository, replacing the MVP in place.

Deferred: the Windows tray application. It is not designed yet; the only
constraints fixed now are that it will be a separate Go module calling
`daemon.Run`, and that the daemon module must stay free of single-OS features.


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
- Ten portal facts the daemon's design depends on are not measured (reset of
  the active person, principal vs active subject, switches that complete after
  a timeout, sibling-to-sibling switches, the personal-code header on data
  endpoints, an absolute session lifetime, one confirmation for several
  portals, EMTA's flow). The list is in `docs/architecture.md`.
- In the MVP `health_switch`, `act` and the per-call `person` overlap. The
  daemon keeps only the per-call form (`as`); see `docs/actors.md`.

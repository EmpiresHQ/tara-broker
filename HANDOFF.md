# Handoff

Everything below was verified by running the code against the live portals. If
you change a fact here, change it in `LOG.md` too and say what you measured.

## What this is

A read-only broker for Estonian state portals. One auth provider holds the
TARA/Smart-ID session per service, and one MCP server exposes that session to
agents. Terviseportaal (health) is complete; EMTA (tax) is the next service.

```
main.go                  CLI: services | login | wait | status | get | refresh | keepalive | mcp | serve
internal/tara            Smart-ID / TARA device-link flow, cookie jar, session store
internal/health          Terviseportaal API client (typed + raw), act-as
internal/actors          generic "who am I acting for" layer (per-service Source)
internal/mcp             23 stdio MCP tools
internal/serve           self-refreshing QR page on :8099
docs/                    health-portal.md (endpoint map), actors.md (identity model)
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

## Current state (2026-12-13)

- `health` session logs in with Smart-ID via device link or QR (`login
  --mode link|qr`), poll is GET-only (`?sessionToken=…`; POST → 403 and kills
  the session), then `POST /auth/accept` stores cookies.
- Health session alive and self-renewing; `/api/auth/current-user` →
  `ALEKSEI REVIN`, `FULL_ACCESS`.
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

## Next: EMTA (maasikas.emta.ee)

`authst` is no longer in the login HTML — the page is a JS SPA and the TARA
handoff happens in an XHR the previous session did not decode. Read `LOG.md`
for what was tried. Suggested path:

1. Log in by hand in the CDP browser, capture `Network` during the redirect
   chain into `maasikas.emta.ee` and find the request that carries the token.
2. Replay in `curl` with the recorded cookies before writing Go
   (see the skill `portal-api-brokering`, step 3).
3. Implement `internal/emta` with the same shape as `internal/health`, then
   register an `actors` Source: EMTA's actors are the person **and their
   companies**, switched by registry code.
4. Add `emta_*` tools, tests, docs and a `LOG.md` entry, then push.

## Conventions that matter

- **Read-only.** No tool submits a form or moves money, ever.
- **Vendor media types byte for byte.** `application/json` where the portal
  wants `application/vnd.health-portal.…+json;version=…` gives 415; a wrong
  `Accept` gives 406. Copy the observed value into a named const.
- **`x-upp-personal-code` on every `/api/*` call** — without it the portal
  answers 400 with an empty body.
- **Session is server state.** Switching the actor flips every process that
  shares the cookie jar; that is why switches are mutex-guarded and restored.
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
- `health_switch` (pin the session) and `act` (agent-owned choice) overlap;
  `act` is the intended interface, `health_switch` is kept for compatibility.
- The dashboard app does not exist yet. Its contract: read
  `actors/<service>.json` and `session-<service>.json`, display state, never
  write the actor choice.

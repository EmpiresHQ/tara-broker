# tara-broker

Keeps Estonian government portals logged in through **TARA** (the state
authentication service) and **Smart-ID**, and hands those sessions to agents —
as a CLI and as an **MCP server**.

Written after finding out that the whole e-state login chain
(`EMTA`, `terviseportaal`, `eesti.ee`, …) funnels through one OIDC provider at
`tara.ria.ee`, which can be driven from plain HTTP: no browser, no contract with
SK ID Solutions, no QR-scanning when you are on a phone.

```
portal  ──302──▶  TARA /auth/init?login_challenge=…  ──▶  Smart-ID (QR | Web2App link)
   ▲                                                        │
   └────── 302 chain + __Host-SESSION cookies ◀── /auth/accept ◀── poll COMPLETED
```

## Status

| portal | flow | state |
|---|---|---|
| `health` — Terviseportaal (`minu.terviseportaal.ee`) | its SSO redirects straight to TARA | works |
| `emta` — e-MTA (`maasikas.emta.ee`) | login page is a JS shell, `authst` is no longer in the HTML | WIP |

`login` produces a real Smart-ID device link and verification code for both
modes; the human step (tap the link / scan the code, PIN1) is the only manual
part. `health` is verified end to end.

## Install

```bash
go install github.com/EmpiresHQ/tara-broker@latest
```

## Use

```bash
tara-broker services                  # portals + stored sessions
tara-broker login health --mode link  # phone: prints a link + code, waits
tara-broker login health --mode qr    # desktop: prints a device link to render as QR
tara-broker status                    # ping stored sessions, alive or redirected to login
tara-broker get health https://minu.terviseportaal.ee/toolaud/et/
tara-broker keepalive health --every 20m   # keeps the TARA SSO session warm
tara-broker mcp                       # MCP server on stdio
```

`--mode link` is the phone path: the `https://smart-id.com/device-link?deviceLinkType=Web2App…`
URL is a universal link that opens the Smart-ID app directly, so nothing has to
be scanned off a screen. `--mode qr` returns the same flow with
`deviceLinkType=QR`.

## MCP

```json
{
  "mcpServers": {
    "tara": { "command": "tara-broker", "args": ["mcp"] }
  }
}
```

Tools: `services`, `login`, `login_wait`, `session_status`, `http_get`.
`login` returns the device link and verification code; show both to the human,
then call `login_wait` to finish the flow and store the session. Everything is
read-only — there is no tool that submits a form or moves money.

## What the broker knows about TARA (measured, not guessed)

- Login page: `https://tara.ria.ee/auth/init?login_challenge=…`; CSRF token in
  `<form id="sidQrCodeForm">` (and in `<meta name="_csrf">`).
- Start Smart-ID: `POST /auth/sid/web2app/init` (phone) or
  `POST /auth/sid/qr-code/init` (QR), body `_csrf=…`, answered with JSON
  `{"deviceLink": …}`.
- Poll: **GET** `/auth/sid/web2app/poll?sessionToken=…` (or `.../qr-code/poll`).
  POST is rejected with `403 Keelatud päring` and kills the session. QR mode
  returns `deviceLink: null` on the first poll; the link appears on the next one.
- Finish: `POST /auth/accept` with `_csrf`; the client then follows the OIDC
  redirect chain back to the portal, collecting `__Host-SESSION` and friends.
- Timeouts from the TARA spec: TARA session 30 min idle, authorization code 30 s,
  ID token 40 s. Portal sessions have their own (unmeasured) lifetimes.
- A warm TARA session re-authenticates silently: with the TARA cookies still
  valid, a new portal login completes without touching the phone.

## Security

A stored session is a full read access to tax or health data. State lives in
`~/.local/state/tara-broker/` (`0700`, session files `0600`), never in the repo.
`TARA_BROKER_HOME` overrides the directory. Treat the machine as holding a live
bank-grade identity: no shared shells, no backups to public storage.

Automating these portals may violate their terms of use even though the traffic
is indistinguishable from a browser. Use it on your own accounts, at your own
risk, and keep it read-only.

## Tests

```bash
go test ./...                                    # offline unit tests
go test -tags probe -run TestDebugPollQR -v ./internal/tara   # live TARA probe
```

## Layout

```
main.go                  CLI
internal/tara/client.go  serialisable cookie jar + HTTP client
internal/tara/flow.go    TARA/Smart-ID state machine (begin → poll → accept)
internal/tara/services.go portal registry
internal/tara/store.go   sessions and pending logins on disk
internal/mcp/server.go   stdio MCP server
```

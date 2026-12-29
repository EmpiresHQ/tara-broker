# The daemon's control socket

The daemon listens on a unix socket in its state directory:

```
<StateDir>/control.sock
```

Its file mode is `0600`; the state directory is `0700`. The file permissions
are the authentication: whoever can open the socket is the owner's own user.
Any program of the same user can reach the socket, so it may try the owner's
password on the unlock route, but only at the shared limited rate below; it
gets no dashboard session and no other rights. There is no TCP port. The socket
offers login, status and owner unlock only; nothing on it creates tokens,
grants or changes settings.

The daemon removes a stale socket file left by a dead process before listening.
A second daemon on the same state directory is refused earlier by the store's
directory lock. When the path is longer than the platform's limit (104 bytes on
macOS, 108 on Linux), the daemon logs a warning and runs without the socket.
The socket is closed and removed at shutdown.

Every route speaks JSON (`Content-Type: application/json`), except the events
stream, which is `application/x-ndjson`. Request bodies may be at most 4 KiB.
A refused request answers `{"error":"<message>"}`; the message is written by
the daemon and never contains portal response text or a saved contact value.
Unknown or repeated query parameters are refused with `400`.

## Paired upgrade (v1 selector change, E19-T7)

The socket and `tara-brokerd login` changed together:

- `POST /v1/login/{service}` accepts only `method` and optional `binding`. The
  former `phone` and `id_code` keys are refused with `400`, even when present
  with empty values. The stored owner details are resolved inside the broker
  and never travel over the socket.
- `DELETE /v1/login/{service}` requires `attempt_id` and cancels that exact
  attempt. A request without it is refused with `400`.
- Scoped event reads take `?attempt_id=`. A legacy read without it still gets
  all the old fields, bound to the attempt it started with.

An old `tara-brokerd login` that still posts `phone`/`id_code` or deletes
without an attempt id fails against the new daemon; update the CLI with the
daemon. An old tray-style events reader that ignores unknown fields keeps
working on the legacy read without `attempt_id`.

## GET /v1/services

Returns one entry per service, in the daemon's service order. `reason` is
always present and carries `tara.Status.Reason` unchanged: `never`, `expired`,
`unsettled` or `unreadable` for a service that has never been connected, whose
session expired or ended after unsettled checks, or whose saved session could
not be read; otherwise it is the empty string. `expires_at` is RFC 3339 in UTC,
or empty when the service has no expiry; `last_error` is empty when the last
refresh or recovery step succeeded. `offers` holds the service's effective
login offers in order; each offer names only its selector and rendering shape,
never a contact value.

```
GET /v1/services

200
[{"service":"health","title":"Terviseportaal","state":"connected","reason":"","expires_at":"2026-12-15T12:00:00Z","last_error":"","offers":[{"binding":"govsso","provider":"govsso","method":"smartid-qr","input":"none","surface":"qr-link"},{"binding":"govsso","provider":"govsso","method":"mobile-id","input":"phone-and-code","surface":"compare","stored_push":true}]}]
```

`stored_push` is omitted when false. Browser-only offers and the local card
stay hidden.

While the broker is locked, each entry also carries `"locked":true` and
`"locked_message":"the broker is locked, the owner must enter the password"`.
Both fields are omitted when the broker is unlocked. An older daemon lacks
these fields, which a client treats as unlocked (`locked` false).

## GET /v1/about

Returns the daemon's version and update facts and the dashboard URL. It takes
no query parameters: any query parameter is refused with `400`. It only reads
the daemon's one update status; it does not start a release check or contact
any host.

```
GET /v1/about

200
{"version":"v1.2.3","latest":"v1.2.4","newer":true,"dashboard_url":"http://127.0.0.1:8788/"}
```

`version` and `latest` are formatted like the dashboard's update status. Before
the first check, or when no checker runs, `latest` is empty and `newer` is
false. A development build is never newer. `dashboard_url` is the address the
dashboard listener actually bound, with a trailing slash; an unspecified
listener host (`0.0.0.0` or `::`) would be reported as loopback (`127.0.0.1` or
`::1`) on the same port. The daemon still refuses wildcard listeners before
startup.

## POST /v1/unlock

Unlocks a locked broker with the owner's password. The route exists only on
the unix control socket; the dashboard port and the MCP port do not answer it.
It calls the same unlock function as the dashboard login, with the same shared
counter and limit (five wrong tries within sixty seconds), and it returns the
same fixed results. Unlocking creates no dashboard session and sets no cookie.
The password is never logged, audited or echoed.

The body has one field, `password`, as a JSON string, within the socket's 4 KiB
bound. Any other field, a repeated or missing `password`, trailing data or a
query parameter is refused with `400` and checks no password.

```
POST /v1/unlock
{"password":"..."}
```

Fixed answers: the `status` value is always present. `wait_seconds` is present
only for `wait`.

```
200
{"status":"unlocked"}
```

```
401
{"status":"wrong_password"}
```

```
429
Retry-After: 60
{"status":"wait","wait_seconds":60}
```

```
409
{"status":"no_password"}
```

```
409
{"status":"recovery_needed"}
```

`unlocked` means every unlock step succeeded, including the one-time session
takeover or restore, so the broker is now open. `wrong_password` counted one
wrong try in the shared counter; `wait` means the limit was reached and the
password was not checked. `no_password` means no admin password is set yet, so
the owner must set one on the dashboard. `recovery_needed` means the stored
wrapped key cannot be opened (after a forced reset, a missing or damaged
wrapper, or a failed unlock step or interrupted takeover); the daemon stays
locked and the owner must recover on the dashboard.

An older daemon has no `/v1/unlock` route (it answers `404`) and no locked
status fields. The tray app behaves as before against it: it shows no locked
state and offers no unlock window.

## POST /v1/login/{service}

Starts a login attempt, the same attempt the dashboard starts, and answers the
attempt id. The body is a selector only: `method` (optional when the broker can
resolve one unambiguous supported offer) and `binding` (optional).

```
POST /v1/login/health
{"method":"smartid-qr"}

202
{"attempt_id":"3f2a1c9e"}
```

```
POST /v1/login/health
{"method":"smartid-code","binding":"native"}

202
{"attempt_id":"3f2a1c9e"}
```

The saved owner contact supplies the personal code for classic Smart-ID and
both the code and confirmed phone for Mobile-ID. Missing saved details are a
fixed setup error from the broker, never a request for raw inputs. The removed
raw fields are refused even when empty:

```
POST /v1/login/health
{"method":"mobile-id","phone":"","id_code":""}

400
{"error":"bad request body"}
```

Refusals: `404` for an unknown or disabled service, `400` for a bad body or
removed field, `409` with the broker's fixed message when the service is
already connected, the selection is unsupported or ambiguous, or the saved
setup is incomplete. Starting a login is audited like the dashboard's begin:
kind `admin`, agent `admin`, tool `login-begin`. No contact value is logged,
audited or returned.

## GET /v1/login/{service}/events

Streams one JSON line per change of the service's login view, checked every
250 ms and flushed at once. Empty fields are omitted; `state` is always
present. The first line is sent immediately.

A scoped read names one attempt with `?attempt_id=`:

```
GET /v1/login/health/events?attempt_id=3f2a1c9e
```

A legacy read without `attempt_id` is bound to the attempt that was current
when the stream started. If that attempt ends, disappears or is replaced, the
stream sends `{"state":""}` and ends without streaming the replacement. A
scoped read whose attempt is not current sends `{"state":""}` and ends.

```
200 Content-Type: application/x-ndjson
{"attempt_id":"3f2a1c9e","binding":"govsso","provider":"govsso","method":"smartid-qr","state":"pending","surface":"qr-link","revision":1,"deadline":"2026-12-15T12:05:00Z","frame_until":"2026-12-15T12:01:00Z","device_link":"smart-id://..."}
{"attempt_id":"3f2a1c9e","binding":"govsso","provider":"govsso","method":"smartid-qr","state":"pending","surface":"qr-link","revision":1,"deadline":"2026-12-15T12:05:00Z","frame_until":"2026-12-15T12:01:00Z","device_link":"smart-id://..."}
{"attempt_id":"3f2a1c9e","binding":"govsso","provider":"govsso","method":"smartid-qr","state":"done","surface":"qr-link","revision":2,"deadline":"2026-12-15T12:05:00Z"}
```

Fields are additive: the old `attempt_id`, `method`, `state`, `device_link`,
`control_code` and `error` remain, and each line also carries `binding`,
`provider`, `surface`, `revision`, `deadline`, `frame_until`, one of
`device_link`, `qr_png` or `control_code` matching the offer's surface, and
the fixed `code` on failure when one is set. Times are RFC 3339 in UTC.

A browser-required owner attempt (`surface` is `widget` or `redirect`) carries
`"browser_required":true` and a single scoped `browser_url` pointing at the
shared `/live/<ticket>` page on the configured dashboard base. The URL is
minted once per event-stream consumer and attempt. Both fields appear only on
the first event line emitted for that attempt; later revisions omit them while
unchanged snapshots stay deduplicated. Old and new clients ignore the additive
fields. The socket never
carries a raw browser launch, `sessionToken`, callback token, browser state,
widget comparison code or saved contact value. `tara-brokerd login` prints that
URL once and leaves opening it to an explicit action by the owner on the owner's
machine; it never launches a browser on the daemon host. Claiming a manual
push-capable widget on the live page also requires an admin session in that
browser. Agent MCP answers never expose this owner URL or any launch value.

`surface` names which prompt field is present. `qr-link` fills `device_link`;
`compare` fills `control_code`; and `qr-png` fills `qr_png` with the standard
Base64 encoding of the PNG bytes, without a `data:` URI prefix. A `widget` or
`redirect` surface fills none of them: the browser page owns input and
comparison, so the event carries only the browser handoff fields above.

```
{"attempt_id":"3f2a1c9e","binding":"native","provider":"direct","method":"smartid-qr","state":"pending","surface":"qr-png","revision":1,"deadline":"2026-12-15T12:05:00Z","frame_until":"2026-12-15T12:01:00Z","qr_png":"iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAAEklEQVR4nAAFAPr/AgAAAAADAAAPAANCp/UOAAAAAElFTkSuQmCC"}
```

Every line is at most 256 KiB; an oversized prompt payload is dropped rather
than truncated. Terminal states omit every prompt credential, and the
internal source, token and person fields are never serialized.

The stream ends after a line whose state is `done` or `failed`, when there is
no attempt (the one line is `{"state":""}`), or when the client goes away.
**The tray app must redraw the QR code on every new `device_link` or `qr_png`**:
the Smart-ID server rejects stale links, so a picture drawn once is useless a
second later. The device link is a login secret: never log it and never write
it to disk.

## DELETE /v1/login/{service}

Cancels one exact attempt, named by `attempt_id`. It answers `204` even when
that attempt is already gone; a stale id never cancels a replacement.

```
DELETE /v1/login/health?attempt_id=3f2a1c9e

204
```

A request without `attempt_id` is refused and cancels nothing:

```
DELETE /v1/login/health

400
{"error":"attempt_id is required"}
```

## Live pages, loopback tunnels and ticket sensitivity

An agent's `login` tool returns a one-time viewer URL for the attempt. Its
origin is the first configured dashboard host (`--extra-host` /
`TARA_BROKERD_EXTRA_HOSTS`) when one is set, else the dashboard listener's
actual address, including the port and IPv6 brackets. A request's own `Host`,
`Origin` or forwarding headers (`Forwarded`, `X-Forwarded-*`) never choose it.

The dashboard listens on loopback by default. To open a live page that was
minted on a headless host from the owner's own machine, forward only the
dashboard port over SSH, for example:

```
ssh -N -L 8788:127.0.0.1:8788 user@host
```

Then open the returned URL with its host replaced by the tunnel's local
address, keeping the port and the `/live/<ticket>` path intact. The tunnel
reaches only the dashboard; close it when the login is finished. The same
loopback path is what `tara-brokerd login` uses over the control socket, and
the terminal still draws the QR or comparison code directly over SSH.

The `<ticket>` in `/live/<ticket>` is a single-use login secret. It is
exchanged once for a scoped, HttpOnly viewer cookie, is bound to that one
attempt, and stops working when the attempt ends, is cancelled or replaced,
the service is disabled, the issuing token is revoked, or the daemon restarts.
Never log a ticket or viewer URL, paste it into a ticket tracker, chat or shared
shell history, or pass it on a command line where other users can read it. The
viewer page shows only the fresh QR picture or comparison code and the generic
state; it never shows admin data, contact details, saved login details or the
raw device link. Saved personal codes and phones never travel in a URL or over
the control socket: they stay in the store and are resolved by the broker.

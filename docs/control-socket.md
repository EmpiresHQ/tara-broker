# The daemon's control socket

The daemon listens on a unix socket in its state directory:

```
<StateDir>/control.sock
```

Its file mode is `0600`; the state directory is `0700`. The file permissions
are the authentication: whoever can open the socket is the owner's own user.
There is no password and no TCP port. The socket offers login and status only;
nothing on it creates tokens, grants or changes settings.

The daemon removes a stale socket file left by a dead process before listening.
A second daemon on the same state directory is refused earlier by the store's
directory lock. When the path is longer than the platform's limit (104 bytes on
macOS, 108 on Linux), the daemon logs a warning and runs without the socket.
The socket is closed and removed at shutdown.

Every route speaks JSON (`Content-Type: application/json`), except the events
stream, which is `application/x-ndjson`. Request bodies may be at most 4 KiB.
A refused request answers `{"error":"<message>"}`; the message is written by
the daemon and never contains portal response text.

## GET /v1/services

Returns one entry per service, in the daemon's service order. `expires_at` is
RFC 3339 in UTC, or empty when the service has no expiry; `last_error` is empty
when the last refresh or recovery step succeeded.

```
GET /v1/services

200
[{"service":"health","title":"Terviseportaal","state":"connected","expires_at":"2026-12-15T12:00:00Z","last_error":""}]
```

## POST /v1/login/{service}

Starts a login attempt, the same attempt the dashboard starts, and answers the
attempt id. The body is either the Smart-ID method:

```
POST /v1/login/health
{"method":"smartid-qr"}

202
{"attempt_id":"3f2a1c9e"}
```

or Mobile-ID with the phone number and personal code:

```
POST /v1/login/health
{"method":"mobile-id","phone":"+3725000000","id_code":"PX9999"}

202
{"attempt_id":"3f2a1c9e"}
```

Refusals: `404` for an unknown or disabled service, `400` for a bad body, `409`
with the broker's message when the service is already connected or otherwise
cannot start a login. Starting a login is audited like the dashboard's begin:
kind `admin`, agent `admin`, tool `login-begin`. Nothing the owner typed is
logged, audited or stored.

## GET /v1/login/{service}/events

Streams one JSON line per change of the service's login view, checked every
250 ms and flushed at once. Empty fields are omitted; `state` is always
present. The first line is sent immediately.

```
GET /v1/login/health/events

200 Content-Type: application/x-ndjson
{"attempt_id":"3f2a1c9e","method":"smartid-qr","state":"pending","device_link":"smart-id://..."}
{"attempt_id":"3f2a1c9e","method":"smartid-qr","state":"pending","device_link":"smart-id://..."}
{"attempt_id":"3f2a1c9e","method":"smartid-qr","state":"pending","device_link":"smart-id://...","control_code":"1234"}
{"attempt_id":"3f2a1c9e","method":"smartid-qr","state":"done"}
```

The stream ends after a line whose state is `done` or `failed`, when there is
no attempt (the one line is `{"state":""}`), or when the client goes away.
**The tray app must redraw the QR code on every new `device_link`**: the
Smart-ID server rejects stale links, so a picture drawn once is useless a
second later. The device link is a login secret: never log it and never write
it to disk.

## DELETE /v1/login/{service}

Cancels the current attempt. Nothing else happens when there is no attempt.

```
DELETE /v1/login/health

204
```

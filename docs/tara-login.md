# The state login (TARA): what is known

Measured, not guessed. The order of the measurements is in [LOG.md](../LOG.md).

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
- Mobile-ID: `POST /auth/mid/init` with `_csrf`, `telephone_number` and `id_code`
  (both are validated server-side: a wrong isikukood is rejected with HTTP 400);
  poll `GET /auth/mid/poll` answers `{"name":"PENDING"|"COMPLETED"}` — the field
  is `name`, not `status`.
- Smart-ID Web2App is bound to the browser that started the flow: opening the
  universal link elsewhere ends in «Kasutaja tuvastamine ebaõnnestus» (user
  identification failed — different browser). That is why tara-broker offers
  Mobile-ID and QR only.
- TARA production offers exactly three non-eIDAS methods, visible as forms on the
  login page: `/auth/sid/qr-code/init`, `/auth/sid/web2app/*`, `/auth/mid/init`.
  The notification-based Smart-ID flow that exists in the TARA-Login source
  (`POST /auth/sid/init` with `idCode`) is **disabled in production** — the route
  answers 404. So there is no "push to the Smart-ID app by personal code" method.
- Timeouts from the TARA spec: TARA session 30 min idle, authorization code 30 s,
  ID token 40 s. How long a portal's own session lives is a fact about that portal: see the plugin's page.
- A warm TARA cookie does **not** silently re-authenticate a portal: replaying
  the service's start URL with a valid `govsso.ria.ee` jar still lands on
  `/auth/init` (the login page). Re-auth costs a new QR/PIN1 confirmation.

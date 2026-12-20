# Dokobit identity provider (as observed)

State: the headless classic Smart-ID binding (`dokobit.Headless`, E22-T4c) is implemented and is the primary path for classic Smart-ID; the embedded widget binding (`dokobit.Embedded`, E22-T4a) is implemented for owner-interactive use; the hosted return is unavailable and adds no offer (E22-T5). Plan: [E22](../../docs/plan/E22-dokobit-perearst24.md). First consumer: [perearst24](../../services/health/providers/perearst24/README.md).

Sources: `HANDOFF-perearst24.md` (a manual widget login through a throwaway page, 2026-12-16) and the E22 owner Additions (headless classic Smart-ID, measured live with the owner on 2026-12-16: three pushes, the third end to end). Anything else is **unknown**.

## Issuer and binding

- Host: `https://id.dokobit.com`, exactly the `dokobitApiPath` the portal's config returns. Refuse any other value.
- The **portal** mints the Dokobit session: perearst24 answers `POST /api/dokobit-session` with `{sessionToken}`. Dokobit returns a one-time token. Only the portal redeems it, at `POST /api/login/dokobit` on the minting jar. The broker never validates a Dokobit token itself.
- The broker's binding is the attempt: one mint, one jar, one token, used once. Measured: sending the `sessionToken` in place of the returned `secretToken` gives 500 from the portal. Unknown: how the portal treats a token from another mint, a replayed token, or a finish on a fresh jar. Refuse each of these locally.
- `sessionToken` sits in id.dokobit.com URL paths (`/auth/{token}`, `/api/authentication/{token}/...`). That cannot be avoided. Never put it, `secretToken`, the personal code or the phone in broker URLs, logs, audit, status, socket or MCP.

## Headless path (primary for classic Smart-ID)

Plain HTTP on the attempt's client, with no browser and no Dokobit JS. Implemented by `dokobit.Headless` (binding key `dokobit-headless`, E22-T4c): classic Smart-ID only, `InputPersonalCode`, `SurfaceCompare`, `StoredPush`, over the three templated provider routes on the exact `https://id.dokobit.com` origin (`GET /auth/{token}`, `POST /api/authentication/{token}/smartid`, `GET /api/authentication/{token}/smartid/status`), with no redirects, one start per attempt and no start retry. The config's action and status path must equal the declared templated paths for the minted token before the start is sent. The four-digit control code is published on the compare surface with a leading zero preserved. `status:"error"` maps to a fixed local refusal, a missing or malformed control code or token is refused before any further request, and session token, secret token and personal code never enter errors or any place except the token path and the two declared request bodies. The exact JSON shape inside each form field descriptor is not recorded, so only the measured route, method, action and status path are enforced:

1. Form config: `GET /auth/{sessionToken}?locale=et&version=2` with `X-Requested-With: XMLHttpRequest`. The answer is HTML with `<div id="dokobit-identity-config">`. Its `data-*` attributes hold HTML-escaped JSON:
   - `data-supported-methods`: `mobile`, `smartid`, `smartcard` for this tenant.
   - `data-smart-id-form`: `{fields{codeSmartid, countrySmartid (value "ee")}, method:"POST", action:"/api/authentication/{token}/smartid"}`.
   - `data-smart-id-status-url`: `/api/authentication/{token}/smartid/status`.
   - `data-mobile-form`: `{fields{phoneMobileid, codeMobileid, phonePrefixMobileid (choice "ee")}, action:"/api/authentication/{token}/mobile"}`.
   - `data-mobile-status-url`.
   - `data-smart-id-qr`: empty, so Smart-ID QR is off and the tenant has classic only.
   - Web-eID and smartcard URLs, and `data-status-complete-url`.

   Take the action and status URLs from this config, never hardcode them. Accept only same-origin relative paths that contain the minted token. The exact JSON shape inside each field descriptor is not recorded.
2. Start: `POST {action}` form-urlencoded `codeSmartid=<personal code>&countrySmartid=ee` with `X-Requested-With: XMLHttpRequest`. The answer is `{status:"ok", control_code:"NNNN"}`: four digits as a string, and a leading zero is possible.
3. Status: `GET {status-url}` every 3 s (the widget default). The Smart-ID timeout is about 90 s. The answers are `{status:"waiting"}`, then `{status:"ok", secretToken}` on approval, or `{status:"error", message}` on refusal or timeout. A POST to the status URL gives 405.
4. The portal finishes with `secretToken`.

Mobile-ID follows the same pattern with the mobile form and status URL. It was **not exercised**. Which headers id.dokobit.com requires beyond `X-Requested-With`, and whether it checks `Origin` or `Referer`, is **unknown**. The broker's minimal header set worked for Smart-ID.

## Input ownership and control code

- Headless: the broker owns the input. It sends the owner's stored personal code (contracts §4, decision 5) once, inside the form body. The owner types nothing. Dokobit returns the control code, and the broker shows it on the owner's surfaces (`Surface: compare`).
- Widget: the person types the personal code into Dokobit's widget, the phone gets the push, and **the widget** shows the comparison code. The broker shows no code of its own.
- No QR was observed. Never present a scan instruction.
- `status:"error"` carries a free-text `message`. Never surface it. Whether refusal and timeout can be told apart without reading it is unknown.

## Widget path (owner-interactive only)

- SDK: `https://id.dokobit.com/js/dokobit-integration.min.js`, `new DokobitIdentity({sessionToken, container, callback})`. The `callback` receives the return token. The shape of the callback argument is not recorded.
- Callback vs hosted return: the callback was observed once (method by the owner's account: classic Smart-ID). The hosted return (`POST /api/dokobit-session/redirect {state}` → `{url}`, back to the portal SPA at `/login/dokobit/redirect?session_token&state`) was **not tried**. It returns only to the portal SPA, so it is unavailable to the broker (E22-T5); see [Hosted return](#hosted-return-e22-t5). State binding for it is unknown.
- Origin: the widget worked from one non-portal throwaway origin. The registered `origin_host`, whether Dokobit enforces one, and whether the SDK can be restricted to one method are all **unknown**.
- Browser storage (third-party cookies, localStorage, sessionStorage): **unknown**. Not measured.
- Isolation policy (from the plan, not measured): serve the wrapper from a separately approved HTTPS site that shares no cookies with the dashboard or the portal. Put no third-party JS in the dashboard. The viewer CSP allows only that one frame origin. Use `frame-ancestors 'none'`, no-referrer and no-store. postMessage checks the exact origin, source, challenge, schema and phase, and the result is posted once. A widget card can never reach the E17 helper.

## Hosted return (E22-T5)

The observed candidate is `POST /api/dokobit-session/redirect` on the portal with a fresh `{state}`, answering `{url}` on `id.dokobit.com`. The only return destination seen is the portal SPA at `/login/dokobit/redirect?session_token&state` on the portal origin. T1 did not try it, and its only landing is the portal SPA. A broker-compatible return would need an exact approved destination, a documented bridge, one-use state, the verified method and the pre-auth jar; none of those was proven beyond the portal-SPA landing.

`redirect.go` implements negative capability validation for that candidate, and the offer stays absent:

- The candidate must be `POST` on `/api/dokobit-session/redirect`, with an exact `https://id.dokobit.com` provider URL (no credentials, fragment or query), a bound pre-auth jar, the one verified classic Smart-ID method and a fresh bounded opaque state.
- A state is one-use: a mismatch is refused without consuming the fresh state, the exact state is accepted once and every replay is refused. No state or token is echoed in an error.
- The destination must be an exact portal-SPA URL with exactly `session_token` and `state`, and the returned state must match. That portal-only landing is refused as unavailable because the broker must not intercept a portal callback or put return tokens in broker URLs.
- A non-portal destination requires a documented broker-compatible bridge. T1 documented none, so an arbitrary bridge label does not enable anything and `hostedReturnOffer` produces no offer. Smart-ID plus redirect therefore stays absent, and no Smart-ID QR surface or scan instruction is invented.

The binding offers only the embedded classic widget (`SurfaceWidget`); a hosted redirect (`SurfaceRedirect`) is not advertised.

## Per-method status for perearst24

| Method | Headless | Widget | Agent stored push, no new owner form |
|---|---|---|---|
| Smart-ID classic | pass | unknown | pass |
| Smart-ID QR | blocked (off) | blocked | blocked |
| Mobile-ID | unknown | unknown | unknown |
| ID card | unknown | unknown | blocked |

Open items, and the E22 rows they gate, are listed in the [perearst24 README](../../services/health/providers/perearst24/README.md#open-items). Contracts §6 now declares both `Embedded` and `Headless`, and the measured addition permits templated provider routes for the headless paths on the exact Dokobit origin; E22-T7a binds perearst24 to `dokobit.Headless`.

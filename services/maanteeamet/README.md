# Maanteeamet / Transpordiamet portal plugin

**Lets an AI assistant identify the logged-in person at the Maanteeamet
(Transpordiamet) self-service portal (`eteenindus.mnt.ee`).**

This is a plugin of [tara-broker](../../README.md). The core logs the person
in and keeps the session; this plugin proves the session and the person's own
identity. Reading tools follow.

## What an assistant can read

| Tool | What it returns |
| --- | --- |
| `whoami` | the personal code (11 digits, without `EE`) and name of the person logged in |

The answer is the usual subject id and name added by the router; the plugin
adds no company names from the role list and never reads contact data.

## What it never touches

- Read only: the only declared request is `GET /pages/main.jsf`. No menu
  click, link, button or form is ever followed, and nothing that changes the
  register is declared.
- The broker always stays the person who logged in. The plugin has no
  identity switching. If the active role on the page is not the person's own
  role name, every call is refused.
- Company names in the role list, contact data and messages are never read
  into a result.
- The main page is parsed strictly: when an expected label is missing, the
  answer is a fixed unreadable answer, never empty data.

## State

Works, as a plugin behind the [plugin contract](../../docs/service-contract.md).
This first part covers login, session, identity check and `whoami`; vehicle,
document and fee reading tools follow.

## What is known about the portal (measured 2026-12-28, GET only)

- Login starts at `GET /oauth2/authorization/govsso` and passes through
  `govsso.ria.ee` to the usual TARA page. ID card login worked end to end.
  No extra hosts are needed.
- `GET /main.jsf` answers 302 to `/pages/main.jsf?lang=et`. The core client
  refuses redirects, so the plugin calls `/pages/main.jsf` directly.
- The session uses three host cookies on the root path, `JSESSIONID`,
  `mntClientId` and `ROUTEID`, and Cloudflare's `__cf_bm` on the domain
  `.eteenindus.mnt.ee`. The manifest declares exactly these four rules on `/`;
  only these are persisted.
- The site is JSF/PrimeFaces and answers HTML only, about 58 KB. Element ids
  such as `j_idt426` change from page to page and are never used.
- A logged-in page has the button `Väljun` and the heading `Tere, <name>!`.
  The logged-out page has `SISENEN` and no `Väljun`. An address that does not
  exist answers 404 with a page that looks logged out; a 404 is never treated
  as a logout.
- On every logged-in page the person's name is in
  `form#rollivalik div.select-role.icon-success > h2 > a` and the 11-digit
  personal code without `EE` in
  `form#rollivalik div.select-role.icon-success > p`. The active role is
  `form#header p.role > span.name`; it is accepted only when it exactly equals
  the person's name from the selected role card. Anything else is refused.
- The portal shows no expiry and the session lifetime was not measured. The
  plugin declares Passive maintenance with a local 15-minute estimate, which
  is a guess, and no keepalive. A clearly logged-out page ends the session; a
  404 or an unreadable page does not. An exhausted estimate never makes the
  automatic ID card login start.
- Errors never repeat a portal response body.

The tests are synthetic: `MARI MAASIKAS`, `48001010001`, a synthetic company
name, and a local fake on exact origins. No live traffic was recorded in the
repository.

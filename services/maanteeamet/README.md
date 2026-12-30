# Maanteeamet / Transpordiamet portal plugin

**Lets an AI assistant read the logged-in person's driving licences, vehicles
and state fees at the Maanteeamet (Transpordiamet) self-service portal
(`eteenindus.mnt.ee`).**

This is a plugin of [tara-broker](../../README.md). The core logs the person
in and keeps the session; this plugin proves the session and the person's own
identity, then reads the portal's pages.

## What an assistant can read

| Tool | What it returns |
| --- | --- |
| `whoami` | the personal code (11 digits, without `EE`) and name of the person logged in |
| `documents` | driving licence documents: kind, number, authority, birth date, validity dates, category, state, category rows and whole-licence notes |
| `vehicles` | vehicles: plate, status, unlabelled detail lines in page order, optional named detail rows, and notices |
| `state_fees` | the prepayment balance amount and payment rows, with `complete: false` when more rows exist than are shown or the page does not prove the list complete |

The answer is the usual subject id and name added by the router; the plugin
adds no company names from the role list and never reads contact data. Vehicle
detail paragraphs are returned as unlabelled text in page order because their
meaning is not confirmed. The balance is returned without the name in its
label. `state_fees` never requests another page.

## What it never touches

- Read only: the declared requests are `GET /pages/main.jsf`, the menu
  navigation `POST /pages/main.jsf` for exactly the three declared menu texts,
  and the three declared `GET` pages for documents, vehicles and state fees.
  The vehicle page's register-changing buttons (owner change, deletion,
  plates), paging controls and every other link or button are never pressed.
- A menu entry is selected only by its exact text from the main page, and its
  form and `PrimeFaces.ab` source id come only from that page. A missing,
  changed or ambiguous entry, or a hidden field that duplicates or overrides
  the action fields, is refused before any POST. The XML navigation reply must
  redirect to that same entry's declared `GET` address, alone or with the single
  query `lang=et`; any other query, host or path is refused.
- The broker always stays the person who logged in. The plugin has no
  identity switching. Every tool checks the main page; the content tools also
  check the content page. On each checked page the active role must be the
  person's own role, compared without regard to letter case, and both the role
  and the personal code must match the person of the operation. A different
  name or a company is refused.
- Company names in the role list, contact data and messages are never read
  into a result.
- Pages are parsed strictly: when an expected label or structure is missing,
  the answer is a fixed unreadable answer, never empty data. A real empty
  vehicle list is reported only from the page reached through the menu, never
  from a direct `GET` (which can say "no records" while vehicles exist).
- The only accepted use of `X-Requested-With: XMLHttpRequest` is this
  navigation endpoint; the core rejects it everywhere else.

## State

Works against synthetic fixtures, as a plugin behind the
[plugin contract](../../docs/service-contract.md). Login, session, identity
check and the four reading tools are covered by tests. The three content pages
were checked live on 2026-12-29 in a throwaway copy with the shapes below.

## What is known about the portal (measured 2026-12-28/29)

- Login starts at `GET /oauth2/authorization/govsso` and passes through
  `govsso.ria.ee` to the usual TARA page. ID card login worked end to end.
  No extra hosts are needed.
- `GET /main.jsf` answers 302 to `/pages/main.jsf?lang=et`. The core client
  refuses redirects, so the plugin calls `/pages/main.jsf` directly.
- The session uses three host cookies on the root path, `JSESSIONID`,
  `mntClientId` and `ROUTEID`, and Cloudflare's `__cf_bm` on the domain
  `.eteenindus.mnt.ee`. The manifest declares exactly these four rules on `/`;
  only these are persisted. `__cf_bm` is optional: it is short-lived, and a
  stored session must survive a restart after it has run out.
- The site is JSF/PrimeFaces: pages answer HTML of about 58 KB, and the menu
  navigation POST answers a small XML partial-response. Element ids such as
  `j_idt426` change from page to page and are never used.
- A logged-in page has the button `Väljun` and the heading `Tere, <name>!`.
  The logged-out page has `SISENEN` and no `Väljun`. An address that does not
  exist answers 404 with a page that looks logged out; a 404 is never treated
  as a logout.
- On every logged-in page the person's name is in
  `form#rollivalik div.select-role.icon-success > h2 > a` and the 11-digit
  personal code without `EE` in
  `form#rollivalik div.select-role.icon-success > p`. The active role is
  `form#header p.role > span.name`; the live page shows it in capitals while
  the role card has normal case. It is accepted when it equals the person's
  name from the selected role card without regard to letter case (Unicode
  aware, including Estonian letters). A different name or a company is
  refused. The greeting `Tere, <name>!` still matches the role card name
  exactly, and the actor's name stays the one from the role card.
- The portal reports no expiry. Measured live on 2026-12-28/29: with a check
  every 4 minutes the session lived just under 4 hours; the last good check
  was 3 h 56 min after login and the next one was logged out. Activity did not
  extend that absolute limit of about 4 hours, and shorter gaps between checks
  made no difference. Idle time longer than 4 minutes was not measured, so do
  not assume the session lasts 4 hours without checks.
- A logged-out session answers `GET /main.jsf` with 200 and a smaller page
  (about 38 KB), without the redirect to `/pages/main.jsf` that a logged-in
  session gets. It was not measured how `/pages/main.jsf`, which the plugin
  calls, answers after logout.
- The plugin declares Probe maintenance every 4 minutes and a hard limit of 4
  hours from authentication. Because the portal reports no expiry, the policy
  also has a fallback Estimate of 4 hours; that is not a claimed idle
  lifetime. Probe never renews the session, and its check is only a read of
  the main page, so it changes nothing on the portal.
- A clearly logged-out page ends the session; a 404 or an unreadable page does
  not. An estimate alone never makes the automatic ID card login start. The
  4-hour limit is a real end, so an enrolled card may log in again when it is
  reached.
- Errors never repeat a portal response body.
- Each content-reading tool (`documents`, `vehicles`, `state_fees`) first reads
  `GET /pages/main.jsf`, checks the session and identity, then sends the exact
  menu navigation POST to `POST /pages/main.jsf`
  with the form's hidden fields, the link's source/id pair, the partial-request
  fields and `X-Requested-With: XMLHttpRequest`. The XML reply is parsed with
  `encoding/xml` and must contain a single redirect to that menu entry's
  declared address, alone or with `?lang=et`; only then is that `GET` page read
  and its identity checked again.
- The documents categories table has four `th` headers, each with a tooltip
  `div` and a `script`, and a `tfoot` with two rows of two cells: a field label
  such as `10.` and a value that may be empty. The non-empty values are
  whole-licence notes, returned in the document's `notes` field as `label` and
  `text`, and are never treated as category rows. An unexpected body shape is
  refused.
- The state fee balance is the amount after the `span.nowrap` label in
  `div.titleTooltipsContainer`. The fee table has six columns: an empty first
  column (the row toggler), `Kuupäev`, `Makse number`, `Summa`, `Makse jääk`
  and an empty last column holding an action link in the rows. All six headers
  are checked, only the four middle cells are returned, and the toggler and
  action link are never returned or followed. The fees widget's own script
  paginator `rows` and `rowCount` decide completeness together with the shown
  `tr[data-ri]` rows; missing or ambiguous values, values borrowed from another
  widget, or more rows than shown mark the list incomplete, and no second page
  is requested.
- The tests are synthetic: `Mari Maasikas` (`MARI MAASIKAS` in the active role
  header), `48001010001`, a synthetic company name, and a local fake on exact
  origins. No live traffic was recorded in the repository.

# Maanteeamet / Transpordiamet (`https://eteenindus.mnt.ee`)

Measured live on 2026-12-28 with an ID card login. Structure only, no values.

## Login and session

- `GET /oauth2/authorization/govsso` → govsso.ria.ee → tara.ria.ee. The page also shows old bank and Mobile-ID buttons; the login button does not use them.
- `GET /main.jsf` answers 302 to `/pages/main.jsf?lang=et`. Use `/pages/main.jsf`.
- Host cookies: `JSESSIONID`, `mntClientId`, `ROUTEID` (Path=/); Cloudflare's `__cf_bm` on `.eteenindus.mnt.ee`.
- JSF with PrimeFaces: HTML only. Ids such as `j_idt426` differ from page to page: never depend on them.
- An unknown address gives 404 with a page that looks logged out.
- A session ends about 4 hours after the login even when it is used every few minutes (measured 2026-12-29). A logged-out `/pages/main.jsf` still answers 200.

## Who is logged in, and in which role

Every logged-in page has the same two places. Both hold the code as 11 digits without `EE`:

- `div#roleDialog form#rollivalik > div.select-role.icon.icon-success`: `h2 > a` is the person's name, `p` holds only the code. The companies follow in `ul.role-list`.
- `div#kontaktDialog form > h2`: name, then the code.

The active role is `form#header p.role > span.name`. For the person it was the person's own name in capitals, while `#rollivalik` has it in normal case; `h2.role-name` in the content was empty. A company role was not opened, so its look is not known: accept only the same name, compared without regard to case, and refuse anything else.

## Reading pages

A click on a menu entry is `POST /pages/main.jsf` with the hidden fields of the link's form (`javax.faces.ViewState` included), the link's id as `<id>=<id>`, and `javax.faces.partial.ajax=true`, `javax.faces.source=<id>`, `javax.faces.partial.execute=@all`, header `X-Requested-With: XMLHttpRequest`. Find the link by its text, and take the id from `PrimeFaces.ab({s:"…"})`. The XML answer has `<redirect url="…">` with the address from the table below plus `?lang=et`; then GET that address.

**A trap:** in a fresh session a direct GET of the vehicle page answers 200 with "Ühtegi kirjet ei leitud." (no records) although there are vehicles. Only after the menu click the list is there. So always go through the menu, and never report an empty list from a page that was opened directly.

| Menu text | Address | Content |
|---|---|---|
| `Minu dokumendid »` | `/pages/juht/minudokumendid/dokumendid.jsf` | `div.asset` per document: `h2` kind (`Juhiluba`), `div.asset-details` with `p` (number, authority) and rows `Sünniaeg:`, `Kehtivuse algus:`, `Kehtivuse lõpp:` (dates `dd.mm.yyyy`), `Kategooria:`; `ul.asset-info` the state; a datatable `…:kategooriad` with a row per category: category, date or text, text, restrictions; its `tfoot` has rows of two cells, a field number and a note for the whole licence, which may be empty |
| `Minu sõidukid »` | `/pages/soiduk/minusoidukid/minuSoidukid.jsf` | `div#minusoidukid:dataTable` with a `div.asset.asset-2` per vehicle: `h2` plate, `div.asset-status`, `div.asset-details p` (make and model, VIN), `table.soiduk-yldinfo` with `Esmane registreerimine:`, `Kategooria:`, `Kere nimetus:`, `Kere värvus:`, `Mootor:`, `Mootori võimsus:`, `Kütus:`, `Käigukast:`, `Veoskeem:`, `Registreerimistunnistus:`, `Registreerimistasu:`; `ul.asset-info` notices |
| `Minu riigilõivud »` | `/pages/juht/riigiloivud/riigiloivudeVaatamine.jsf` | the balance (see below), and a datatable `…:riigiloivuEttemaksud` with six columns: an empty one (row toggler), `Kuupäev`, `Makse number`, `Summa`, `Makse jääk`, and an empty one with an action link; it can have pages |

The order and meaning of the two `p` lines of a vehicle is a guess from their look. Not every vehicle has the same rows (a trailer or another category has a different plate form).

Not opened on purpose: messages (`Minu teated`, reading may count as receipt), applications, contact data, roles, everything that changes the register. The menu entry for finished vehicle operations was not found by its public text.

### State fees: balance and pages

- Balance: `div.titleTooltipsContainer`, before the table. `span.nowrap` holds `<name> ettemaksu jääk on`; the amount is the text right after the span, inside the div, as `9,99 €`. The label holds the person's name: match its end, never return it.
- Pager: `div#…:riigiloivuEttemaksud_paginator_bottom` with `a.ui-paginator-page` per page (`ui-state-active` is the current one) and `a.ui-paginator-next`, which has `ui-state-disabled` when there is no next page.
- The size stands in the page's script: `PrimeFaces.cw("DataTable","widget_…_riigiloivuEttemaksud",{…paginator:{…rows:N,rowCount:M,page:0,…}…})`. The list is complete when `rowCount` is not above `rows` and equals the number of `tr[data-ri]`. Only one page was seen, so the request for a second page is not measured: with more rows, say that the list is incomplete.

# Warning fines plugin

**Lets an AI assistant read warning fines from traffic cameras on the Estonian police warning fines portal (`hoiatustrahv.politsei.ee`).**

This is a plugin of [tara-broker](../../README.md). The core logs you in and keeps the session; this plugin knows where the warning fines are and returns them in the portal's own field names. It never pays.

```mermaid
flowchart LR
    ai["AI assistant"] -- "fines?" --> core["tara-broker core"]
    core -- "your session" --> plugin["fines plugin"]
    plugin -- "reads and confirms receipt" --> portal["Hoiatustrahvide portaal"]
    plugin -- "short answer" --> ai
```

## What an assistant can read

| Command | What it returns |
| --- | --- |
| `whoami` | the logged-in person's personal code and name |
| `fines` | warning fines of the person and of the companies they represent |
| `fine` | one fine by number; confirms it as received when the portal requires it |

The `fine` tool confirms receipt exactly as the portal's own page does: a fine in
`KATTESAAMATA` is confirmed as received, and a fine in `JOUSTUNUD` is noted.
The answer's `confirmed` field says whether that happened. Paying is never a tool.

## What it never touches

Remembering a fine, PDF and BDOC downloads, the PDF/BDOC checks, the bank links
and every payment endpoint are left out on purpose. The plugin has no identity
switching: a company's fines come in the same answer as the person's.

## State

Works, as a plugin behind the [plugin contract](../../docs/service-contract.md). Plan: [E11](../../docs/plan/E11-fines.md).

## What is known about the portal (measured, not guessed)

- Login starts at `GET /autentimisele` and passes through `autentimine.smit.ee`.
  The portal host is `hoiatustrahv.politsei.ee`; the session is one `SESSION`
  cookie.
- `GET /api/user` answers `{"valid":true,"msg":null,"data":{"personalCode":"…","name":"…","selectedLanguage":null}}`.
  Without a session it answers the same 200 with `personalCode` and `name` null.
- `GET /api/trahviteated` answers the person's group (`eraTrahvidGrupp`) and the
  companies' groups (`jurTrahvidGruppList`). Without a session it answers 500.
- One fine is `GET /api/trahviteade/{nr}`. Confirming receipt is
  `PUT /api/trahvkattesaadud` and `PUT /api/trahvjoustunud` with
  `{"trahviteateNr":"<nr>"}`.
- Every request carries `Accept: application/json` and no CSRF token; the two
  PUTs also carry `Content-Type: application/json`.
- The page's session timer is 14 minutes.

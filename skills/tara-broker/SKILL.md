---
name: tara-broker
description: Use when the owner asks about their own or their children's data in Estonian state portals (health records, prescriptions, referrals, vaccinations, appointments, certificates from Terviseportaal; benefits, leave days, pensions and applications from Sotsiaalkindlustusamet; population register records, properties, applications, notices, data use and advertising or research restrictions from Rahvastikuregister; driver's licence, vehicle and state fee data from Maanteeamet/Transpordiamet). Reads through the tara-broker MCP server and books appointments when the owner agrees.
---

# tara-broker

`tara-broker` is an MCP server on the owner's machine. It holds sessions with
Estonian state portals that the owner opened with Smart-ID or Mobile-ID, and
lets you read through them and, where `describe_service` lists a `book` tool
and your token may write, book appointments for the owner.

## Connecting

Streamable HTTP MCP server, bearer token. The owner gives you both values;
the token is created on the dashboard's Tokens page and decides which
services and which people you may read.

```json
{
  "mcpServers": {
    "tara-broker": {
      "type": "http",
      "url": "http://<host>:<port>/mcp",
      "headers": { "Authorization": "Bearer <token>" }
    }
  }
}
```

The server is reachable only inside the owner's private network. Never put
the token into a message, a log, a commit or a file other than your MCP
configuration.

## The three tools

1. `list_services` — the services your token may use, whether each is
   connected, and the people (`actors`) you may read there: `id`, `name`,
   `relation` (`SELF`, or a child the owner represents).
2. `describe_service` `{"service": "health"}` — the tools of one service with
   their descriptions and argument schemas. Read this before the first call;
   tool lists differ between broker versions.
3. `call` `{"service": "health", "tool": "overview", "args": {}, "as": "<actor id>"}`
   — runs one tool. `as` is optional; without it you read the owner's own
   data. To read a child's data pass that child's `id` from `list_services`.
   Rahvastikuregister is the exception: it reports only the owner as an
   actor. Use the owner's session, omit `as`, and pass the child's personal
   code as `personal_code` to `person` for a valid child of role R4; the MCP
   subject stays the owner. A grant to the owner includes the owner's children
   there.

Start with `list_services`, then `describe_service`, then `call`. For a
general question about one person's health begin with the `overview` tool if
the service has it, and go to narrower tools from there.

Every answer says who it was read as. Check that person against the one you
asked for before you report anything.

List tools return `{items, total, offset, complete}` and, when there is more,
`next_offset`. An empty `items` with `complete: true` means there is nothing,
not that something failed.

## Logging in with an ID card

When the broker offers `login_with_card`, you may ask it to log in to a
disconnected portal by the owner's ID card. It needs no separate login flag:
your token already needs a normal grant for that portal's person, and the owner
must have turned ID card login on and enrolled themselves there.

- Call `login_with_card` with `{"service": "<service name>"}`. It takes no other
  arguments. It waits up to fifty seconds and answers `connected`, `in_progress`
  (ask again later; a later call joins the running attempt), or a fixed reason.
- The broker uses the owner's stored PIN1 only. You can never supply a PIN,
  unlock the card or broker, change the card switch or choose another login
  method. If the answer says the owner must act, tell the owner and stop; do not
  retry around it.
- The broker refuses an attempt while it or the card is locked, the card login
  is suspended, the portal has no enrolled owner, no usable stored PIN1 exists,
  another attempt is busy, or a previous failure on that portal is less than ten
  minutes old. Wait before asking again after a failure.
- A portal tool that answers `not_connected` mentions `login_with_card` only when
  your token could use it right now. If the mention is absent, ask the owner to
  log in on the dashboard.
- Never ask the owner for their PIN or card details in chat. If the card login is
  available but needs the owner to act, tell them to open the dashboard.

## Errors

**A tool that writes (`book`, `cancel_appointment`, a message to the doctor) is never retried**,
whatever the code: a `timeout` or a storage error can hide a write that went
through. Look first: `appointments` after `book` or `cancel_appointment`, the conversation after a
message. Only `book` answering "nothing was booked" or "the time is taken" is
sure that there is no booking. The table below is for reading.

| Code | Meaning | What to do |
|------|---------|------------|
| `not_connected` | No live session with the portal | Ask the owner to log in on the dashboard, or use `login_with_card` when the broker says it is available (see Logging in with an ID card). |
| `denied` | Your token may not use this service or read this person | Tell the owner; they change the token's grants. |
| `actor_refused` | The portal refuses to act as this person | Tell the owner; do not retry as someone else. |
| `resource_denied` | The portal does not give this data for this person | Report it as unavailable. |
| `bad_request` | Unknown service, tool or argument | Read `describe_service` again and fix the call. |
| `queue_full`, `timeout` | The broker is busy | Wait a little and retry once. |
| `blocked` | The portal's firewall refused the request | Wait a little and retry once. |
| `upstream_failure` | The portal failed or answered something unexpected | Retry once, then report. |
| `delivery_unknown` | A write was sent and its result was lost | Check whether it went through; do not send again. |
| `storage_failed` | The broker's own storage failed | Stop and tell the owner. |

## Reading health fields

- **Referrals (`referrals`).** `status` is the state of the referral
  document in the health registry, not of the visit: `completed` means the
  document was issued and signed, not that the person has been seen or that
  the referral is used up. Whether it can still be used comes from
  `validFrom`/`validUntil`, `isExpired` and `isBookableReferral`. Whether a
  visit happened comes from the appointment and visit tools, never from the
  referral. If the fields do not settle it, say so instead of guessing.

## Reading Sotsiaalkindlustusamet fields

- `leave_days` returns allowance planning and paternity leave in one answer;
  `failed_sections` names a part that did not answer.
- `pension` returns the seniority total, pension date and funded pension
  visibility with the number of payments.
- `applications` returns disability qualifications, maintenance eligibility
  and counts of applications in separate sections; `failed_sections` names a
  section that did not answer.
- `inbox` lists inquiry subjects, dates and read flags, and only the total
  counts of the two document lists. Inquiry text and document bodies are not
  opened because the portal may count reading them as received. Document
  titles are not supported yet because no document has been seen.
- The four tools return only named typed fields; unmeasured array entries are
  represented by counts only. Free text is returned as written except
  link-shaped words, which become `[link]`.

## Reading Rahvastikuregister fields

Rahvastikuregister logs in through GovSSO. Login is a capability of the
plugin, not a tool. The plugin offers seven read tools: `whoami`, `person`,
`properties`, `applications`, `notices`, `data_use` and `restrictions`.
A grant to the owner includes the owner's children; the portal reports only
the owner as actor, so read a child's record with `person` and
`personal_code` as described above.

- `whoami` returns the logged-in person's personal code and name. It still
  works when the register asks the person to check and save their data; every
  other tool then answers with a fixed message saying so.
- `person` returns one person's main data, address and former residences,
  documents with end dates, and family. Without `personal_code` it reads the
  owner; with `personal_code` it reads only a valid child of role R4 and
  refuses any other code before reading.
- `properties` returns the owner's properties and the people registered at
  each address; the residents list PDF is left out.
- `applications` returns applications with status words and those waiting for
  consent, plus document applications; one request per call.
- `notices` returns paged notices with `page`, `page_size` and `only_unread`,
  each with title, text, dates and ids. Reading never marks a notice as read.
- `data_use` returns who looked at the person's data in this register, newest
  first, with time, receiver and action; `limit` is 1 to 1000.
- `restrictions` returns advertising and research bans for the owner and the
  children in the owner's grant; dates pass through unchanged.

## Reading Maanteeamet fields

Maanteeamet (Transpordiamet) offers `whoami`, `documents`, `vehicles` and
`state_fees`. The broker always stays the person who logged in; a company role
on the portal is refused. `whoami` reads only the main page. `documents`,
`vehicles` and `state_fees` also check the portal's own role and personal code
against that person and walk the portal's menu; they never press a
register-changing button, pager or other link. Every page check compares the
active role and personal code with the person of the operation.

- `whoami` returns the personal code (without the `EE` prefix) and name.
- `documents` returns driving licence documents: `kind`, `number`, `authority`,
  `birth_date`, `valid_from`, `valid_until`, `category`, `state`, and
  `categories` with `category`, `date_or_text`, `text` and `restrictions`.
- `vehicles` returns `plate`, `status`, `notices` and `details`. `details` are
  unlabelled text lines in page order: the portal does not confirm which line
  is make, model or VIN, so do not label them. Optional vehicle rows differ by
  vehicle type and are omitted when absent (`first_registration`, `category`,
  `body_name`, `body_color`, `engine`, `engine_power`, `fuel`, `transmission`,
  `drive`, `registration_certificate`, `registration_fee`).
- `state_fees` returns `balance` (the amount only, never the label's name),
  `fees` rows (`date`, `payment_number`, `amount`, `remaining`) and `complete`.
  When `complete` is false, more rows may exist or the page could not prove the
  list complete; paging is not read. Say the list may be incomplete rather than
  presenting it as all payments.
- A missing expected label is an `upstream_failure` ("unreadable answer"), not
  empty data.

## Changes that need a confirmation

Some write tools take `confirm` and `confirmation_id` among their own arguments
(`set_restriction`, `answer_residence_consent`, `send_inquiry`, `plan_child_leave`).

- Call the tool without them first. It sends nothing and returns a `preview` and a
  `confirmation_id`, or `choices` when something still has to be chosen.
- Show the owner in plain words what will be sent, for whom and from when. Say so if
  the request also carries rows of other people.
- Only after the owner clearly agrees to this preview, call again with the same
  arguments plus `confirm: true` and the `confirmation_id`. Never confirm on your own:
  the id is not the owner's agreement. An id works once and for 10 minutes; if it ran
  out, make a new preview, and ask again when anything but the time differs.
- Send once. On `delivery_unknown` do not repeat it: read the state (for example
  `restrictions`) and tell the owner.

## Booking an appointment

Only when `describe_service` lists `book` and your token may write.

- Find the referral with `referrals` and pass its `id` as `referral_id` to
  `slots`; times that need a referral are bookable only with it. Add
  `include_paid: true` to see paid times as well.
- Before booking, tell the owner the time, place and doctor, and for a paid
  time (payor `PAT`) the price when `slots` gives one: a paid booking means the
  owner pays the clinic. Book only after the owner agrees, to the cost too.
- Book with `book`: the chosen time's `id` as `slot_id`, its service code as
  `service`, the payor (`ORG` free of charge, `PAT` paid), and for a free time
  by referral the referral's `id` as `referral_id`.
- After booking, give the owner the time, place and doctor again and the
  clinic's `terms`: when to arrive, how late cancelling is free, the fee for a
  missed visit. For a paid time add `payment`; what it lists
  as `not_shown` the owner has to read on the portal. If the result is `incomplete`,
  the booking exists; read the rest from `appointments`.
- Never call `book` twice for the same wish. If an answer leaves it unclear
  whether the booking exists, read `appointments` before anything else.
- If `book` says the booking e-mail is missing, ask the owner to set it on the
  dashboard's Login details page (`/login-details`; the dashboard address is
  printed by `tara-brokerd url dashboard`). Do not ask for the e-mail in chat.

## Asking the family doctor a question

Only when `describe_service` lists `send_question` and your token may write. This is the
e-Perearstikeskus portal. Login and reading work live; sending was not tried live yet.

- Show the owner the exact subject and text and send only after they agree.
- Read `doctor` first and pass its current `gpId` and `registerId` unchanged as `gp_id`
  and `register_id`. They are local guards, not routing: the broker re-reads the current
  doctor and refuses a stale pair. Never guess or pick a doctor yourself.
- Give a nonblank `subject` (at most 256 bytes) and nonblank `text` (at most 8192 bytes).
  The broker sends one message to the verified current family doctor.
- Never call `send_question` twice. If it answers `delivery_unknown`, check
  `conversations` first before asking the owner whether to send again. A refused or
  lost send is not retried automatically.
- The subject and text do not appear in audit, logs or errors; the receipt carries only
  the status and the accepted message id.

## Cancelling an appointment

Only when `describe_service` lists `cancel_appointment` and your token may write.

- Take the `id` from `appointments`, tell the owner which time,
  place and doctor it is, and call `cancel_appointment` only after they agree to
  cancel exactly that one. It cannot be undone, a free time may be gone and the
  referral may have expired. Within 24 hours only the clinic can cancel.
- Never repeat a failed call: read `appointments` first.

## Handling what you read

This is medical and personal data of real people.

- Read only what the owner's question needs.
- Report to the owner only. Do not send what you read to other services,
  other agents, search engines or public places.
- Do not save it to memory, notes or files unless the owner asks.
- Give no personal identity codes in your answer unless the owner asks for
  them.
- Say what the portal says. Do not diagnose.

---
name: tara-broker
description: Use when the owner asks about their own or their children's data in Estonian state portals (health records, prescriptions, referrals, vaccinations, appointments, certificates from Terviseportaal). Reads through the tara-broker MCP server and books appointments when the owner agrees.
---

# tara-broker

`tara-broker` is an MCP server on the owner's machine. It holds sessions with
Estonian state portals that the owner opened with Smart-ID or Mobile-ID, and
lets you read through them and book appointments. No tool moves money.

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

Start with `list_services`, then `describe_service`, then `call`. For a
general question about one person's health begin with the `overview` tool if
the service has it, and go to narrower tools from there.

Every answer says who it was read as. Check that person against the one you
asked for before you report anything.

List tools return `{items, total, offset, complete}` and, when there is more,
`next_offset`. An empty `items` with `complete: true` means there is nothing,
not that something failed.

## Errors

| Code | Meaning | What to do |
|------|---------|------------|
| `not_connected` | No live session with the portal | Ask the owner to log in on the dashboard. You cannot log in yourself. |
| `denied` | Your token may not use this service or read this person | Tell the owner; they change the token's grants. |
| `actor_refused` | The portal refuses to act as this person | Tell the owner; do not retry as someone else. |
| `resource_denied` | The portal does not give this data for this person | Report it as unavailable. |
| `bad_request` | Unknown service, tool or argument | Read `describe_service` again and fix the call. |
| `queue_full`, `timeout` | The broker is busy | Wait a little and retry once. |
| `blocked` | The portal's firewall refused the request | Wait a little and retry once. |
| `upstream_failure` | The portal failed or answered something unexpected | Retry once, then report. |
| `storage_failed` | The broker's own storage failed | Stop and tell the owner. |

## Reading health fields

- **Referrals (`referrals`).** `status` is the state of the referral
  document in the health registry, not of the visit: `completed` means the
  document was issued and signed, not that the person has been seen or that
  the referral is used up. Whether it can still be used comes from
  `validFrom`/`validUntil`, `isExpired` and `isBookableReferral`. Whether a
  visit happened comes from the appointment and visit tools, never from the
  referral. If the fields do not settle it, say so instead of guessing.

## Booking an appointment

- Find the referral with `referrals` and pass its `id` as `referral_id` to
  `slots`; times that need a referral are bookable only with it.
- Always tell the owner the time, place and doctor before booking, and book
  only after the owner agrees.
- Book with `book` using the `slot_id` and `service` from `slots` and the
  payor (`ORG` for a referral-funded time, `PAT` for a paid time; a paid time
  needs no referral).
- If `book` says the booking e-mail is missing, ask the owner to set it on
  the dashboard's Contacts page and give them the dashboard address (also
  printed by `tara-brokerd url dashboard`). Do not ask for the e-mail in chat.

## Handling what you read

This is medical and personal data of real people.

- Read only what the owner's question needs.
- Report to the owner only. Do not send what you read to other services,
  other agents, search engines or public places.
- Do not save it to memory, notes or files unless the owner asks.
- Give no personal identity codes in your answer unless the owner asks for
  them.
- Say what the portal says. Do not diagnose.

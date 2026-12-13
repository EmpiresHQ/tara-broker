# Actors: who the agent is acting for

A single session can represent several identities — you, your children, your
companies. Which one is active is **agent context**, not a dashboard setting:
the agent picks it, keeps it across calls, and the dashboard only displays it.

## Model

- An **actor** is `{id, name, kind, relation}`: isikukood or registry code,
  display name, `person`/`company`, and the portal's own relation token
  (`SELF`, `CHILD1`, `MOTHER1`, `FATHER1`, `BOARD_MEMBER`, …).
- Every service plugs a **Source** into `internal/actors`:
  `Actors()` lists what the session may act for, `Activate(id)` switches,
  `Active()` reports the current one.
- `act` applies the choice to the session **and** writes
  `$TARA_BROKER_HOME/actors/<service>.json` (0600). The file is what the
  dashboard reads to show "acting as …"; the agent is what writes it.
- `person` on a single tool call is a temporary override: switch, run, restore
  to whoever was active before. It does not touch the remembered choice.

## Terviseportaal

`Actors()` returns the authenticated person plus everything from
`GET /api/auth/representatives`, and `Activate()` is the session-wide
`PUT /api/auth/current-user`.

Measured quirk: the list is **relative to the active subject**. As the father
you see three children (`CHILD1`); as one of the children the same endpoint
returns her parents (`MOTHER1`, `FATHER1`) instead of her siblings.

Relations are not permissions. Switching to a child returns 200; switching to
the other parent returns **404** with an empty `{"code":"","params":{}}` — the
portal shows the relation but refuses the switch. So `act` cannot walk from a
child to an adult, and the broker marks `MOTHER*`/`FATHER*` actors
`switchable:false` instead of offering them.

## Other services (designed, not built)

- **EMTA** — actors are the person and every company where you are a board
  member; the switch is the company registry code the e-MTA UI carries in its
  XHR, not a PUT.
- **Transpordiamet** — actors are the person and companies; vehicles belong to
  a company, so the same actor list drives the vehicle list.
- Both will implement the same `Source` interface, so `actors`/`act` and the
  dashboard need no changes when they land.

## Tools

| tool | args | effect |
|---|---|---|
| `actors` | `service` | list identities, `*` marks the active one, plus the remembered choice |
| `act` | `service`, `actor` | switch the session and remember it |
| any `health_*` read | `person` (optional) | act as that person for this call only |

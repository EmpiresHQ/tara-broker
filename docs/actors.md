# Actors: who the agent is acting for

A single session can represent several identities — you, your children, your
companies. This file describes the identity model of the daemon
([architecture.md](architecture.md)) and, at the end, what the MVP code does
today, which is different.

## Model (daemon)

- An **actor** is `{id, name, kind, relation, switchable}`: isikukood or
  registry code, display name, `person`/`company`, the portal's own relation
  token (`SELF`, `CHILD1`, `MOTHER1`, `FATHER1`, `BOARD_MEMBER`, …) and whether
  the portal lets the session act as it.
- **One session per service serves every actor.** There are no per-actor
  sessions.
- **The actor is explicit in every call**: the `as` argument of the router's
  `call` meta-tool. Without it the call runs as the authenticated person.
  Nothing is remembered between calls — not per agent, not per service, not on
  disk.
- **The actor is set before the call, never restored after it.** The daemon
  remembers which actor the session is on, compares it with the wanted one
  under the session lock and switches only when they differ. Because nothing
  has to be switched back, a failed restore cannot leave the session on the
  wrong person.
- **Switching belongs to the service.** The contract is "run this call as actor
  X", not "switch the session": one portal keeps the subject server-side,
  another takes it as a request parameter.
- **An agent's token lists the actors it may use.** A call with an actor
  outside the token, or one marked `switchable:false`, is rejected before the
  portal is touched.
- Every call is written to the audit log with its actor.

## Terviseportaal (measured)

The list of actors is the authenticated person plus everything from
`GET /api/auth/representatives`; the switch is the session-wide
`PUT /api/auth/current-user`.

The list is **relative to the active subject**. As the father you see three
children (`CHILD1`); as one of the children the same endpoint returns her
parents (`MOTHER1`, `FATHER1`) instead of her siblings. The daemon therefore
builds the list as the authenticated person, not as whoever the session
happens to be on.

Relations are not permissions. Switching to a child returns 200; switching to
the other parent returns **404** with an empty `{"code":"","params":{}}` — the
portal shows the relation but refuses the switch. `MOTHER*`/`FATHER*` actors
are marked `switchable:false` instead of being offered.

Not measured: whether the portal resets the active person by itself, for
example on `/sso/refresh`. If it does, the daemon cannot rely on its memory of
the current actor and has to read `/api/auth/current-user` before every call.

## Other services (designed, not built)

- **EMTA** — actors are the person and every company where you are a board
  member; the switch is the company registry code the e-MTA UI carries in its
  XHR, not a PUT.
- **Transpordiamet** — actors are the person and companies; vehicles belong to
  a company, so the same actor list drives the vehicle list.

## What the MVP does today

The MVP code (`internal/actors`, `internal/health/actas.go`) predates the model
above and is not carried into the daemon.

| tool | args | effect in the MVP | in the daemon |
|---|---|---|---|
| `actors` | `service` | list identities, `*` marks the active one, plus the remembered choice | part of the "list services" meta-tool, without a remembered choice |
| `act` | `service`, `actor` | switch the session and remember it in `actors/<service>.json` | gone |
| `health_switch` | `id_code` | pin the session to a person | gone |
| any `health_*` read | `person` (optional) | switch, run, restore to whoever was active before | `as` on the call; set before, not restored |

The MVP's sticky choice is shared by every process that holds the cookie file,
so one agent's `act` silently changes what another agent reads. That is why the
daemon drops it.

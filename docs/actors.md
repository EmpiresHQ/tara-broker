# Actors: who the agent is acting for

A single session can represent several identities — you, your children, your
companies. This file describes the identity model of the daemon
([architecture.md](architecture.md)) and, at the end, what the MVP code does
today, which is different.

## Model (daemon)

- An **actor** is `{id, name, kind, relation, switchable}`: isikukood or
  registry code, display name, `person`/`company`, the portal's own relation
  token (`SELF`, `CHILD1`, `MOTHER1`, `FATHER1`, `BOARD_MEMBER`, …) and whether
  the portal lets the session act as it. `switchable` has three values — yes,
  no, unknown. A new relation starts as unknown and a switch may be attempted;
  a verified switch makes it yes; a refusal makes it no only if the switch
  started from the principal, and then it stays no until the owner asks for a
  rediscovery. Nothing is rejected by relation name alone.
- The **principal** is the person who authenticated with Smart-ID. It is
  stored in the database when the session is created and never inferred from
  whoever the session happens to be on: after a restart the portal may still
  resolve the session to a child.
- **One session per service serves every actor.** There are no per-actor
  sessions.
- **The actor is given per call**: the optional `as` argument of the router's
  `call` meta-tool. Without it the call runs as the principal. Nothing is
  remembered between calls — not per agent, not per service, not on disk.
- **The actor is made sure of for every call, never restored after it.** The
  daemon does not release data on the strength of its memory of who the
  session is on. If the portal refuses a data request whose personal-code
  header differs from the active subject (to be measured first), every read
  verifies itself. Otherwise each call starts by reading the current actor
  from the portal, switches if needed and reads it again; after an ambiguous
  switch (timeout, 5xx, broken connection) the call fails without data and
  later calls also check the actor at their end for a while.
- **A switch cannot be cut in half.** It runs on its own short timeout,
  detached from the caller's timeout and from shutdown.
- **One call is one exclusive operation.** The subject cannot change between
  the portal requests a single tool makes.
- **Switching belongs to the service.** The contract is "run this call as actor
  X", not "switch the session": one portal keeps the subject server-side,
  another takes it as a request parameter.
- **An agent's token is granted specific actors**, bound to the principal. A
  call with an actor outside the grant, or one known not to be switchable, is
  rejected before the portal is touched. Listing actors returns only the ones
  the token is granted, not the whole family.
- **A grant covers what the portal returns about that actor**, including
  relatives named inside the records. The daemon does not redact them.
- Actors, grants and the principal live in the daemon's SQLite database.
- Every call is written to the audit log with the requested and the verified
  actor.

## Terviseportaal (measured)

The list of actors is the authenticated person plus everything from
`GET /api/auth/representatives`; the switch is the session-wide
`PUT /api/auth/current-user`.

The list is **relative to the active subject**. As the father you see three
children (`CHILD1`); as one of the children the same endpoint returns her
parents (`MOTHER1`, `FATHER1`) instead of her siblings. The daemon therefore
establishes the principal first and only then reads the list.

Relations are not permissions. Switching to a child returns 200; switching to
the other parent returns **404** with an empty `{"code":"","params":{}}` — the
portal shows the relation but refuses the switch. That refusal is recorded for
that actor as `switchable: no`; it is a measurement about one relation, not a
rule for every `MOTHER*`/`FATHER*`.

Not measured:

- whether the portal resets the active person by itself, for example on
  `/sso/refresh`; if it does, the subject has to be verified before every call,
  not only after a switch;
- whether the portal can report the principal separately from the active
  subject; if not, the principal can only be read right after login;
- whether a switch can still complete on the portal after the request timed
  out;
- whether the session can go from one child directly to another;
- whether data endpoints check `x-upp-personal-code` against the active
  subject (`representatives` ignores it).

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
| any `health_*` read | `person` (optional) | switch, run, restore to whoever was active before | `as` on the call; established and verified before, not restored |

The MVP's sticky choice is shared by every process that holds the cookie file,
so one agent's `act` silently changes what another agent reads. That is why the
daemon drops it.

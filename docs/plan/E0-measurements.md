# E0. Measurements and fixtures

**Executor: SENIOR with HUMAN. Not for the CODER.** These tasks touch the live Terviseportaal and need the owner's phone.

Rules for this epic: use the MVP binary and its stored session; only GET requests plus the already-measured `PUT /api/auth/current-user`; never submit a form; always leave the session on the owner at the end; write down the exact request and the exact status of every probe.

What waits for this epic: E4-S1 and everything after it need the fixtures (T8); E4-T2 is accepted only after T3 has confirmed that a fresh session resolves to the person who logged in; the rehearsal E7-T6 needs T2. Nothing else waits: the core (E3) is built on the identity check that is correct whatever T1 shows, and T1 can later allow the simplification E3-T21.

## E0-T1. Personal-code header against the active subject

**Goal:** learn whether a data endpoint refuses a request whose `x-upp-personal-code` differs from the session's active subject.

**Do**
1. Session on the owner. `GET /api/prescriptions` (with the usual window and Accept) sending a child's code in `x-upp-personal-code`. Record status and whose data came back (compare one identifying field, do not store the body).
2. Switch the session to that child. Repeat with the owner's code in the header.
3. Repeat step 1 for `/api/health-history` and `/api/settings/practitioner`.
4. Switch back to the owner and verify with `GET /api/auth/current-user`.

**Outcome to record:** for each endpoint one of: "refused (status N)", "served the session's subject", "served the header's person".

## E0-T2. Two sessions for one person

**Goal:** learn whether a login in the owner's browser kills the daemon's session.

**Do**
1. With the MVP session alive, the owner logs in to Terviseportaal in a normal browser.
2. `GET /sso/token-info` from the MVP session. Record the status.
3. The owner logs out in the browser. Repeat step 2.

## E0-T3. What a fresh session looks like

**Goal:** confirm that a new session starts on the principal, and find a field that tells the principal from the active subject.

**Do**
1. Fresh login. Record `representationTypes` and `roles` from `current-user` (values only, no personal data).
2. Switch to a child. Record the same fields.
3. Look for any field in `current-user`, `token-info` or the response headers that still names the owner while the subject is the child.

## E0-T4. Does the subject reset by itself

**Do**
1. Switch to a child. Call `/sso/refresh`. Read `current-user`.
2. Leave the session idle for 12 minutes (one refresh at minute 10 by the keepalive). Read `current-user`.

## E0-T5. Child to child

**Do:** with the session on child A, `PUT current-user` for child B. Record the status. Return to the owner.

## E0-T6. Late switch

**Do:** send the switch PUT with a client timeout of 1 ms so that the client gives up before the answer. Wait 5 seconds. Read `current-user`. Repeat five times. Record how often the switch was applied anyway.

## E0-T7. Lifetime and logout

**Do**
1. Keep one session refreshed for 24 hours; record whether it is still alive.
2. Look in the SPA's network traffic for a logout request; record method and path. Do not call it on the daemon's session yet.

## E0-T8. Fixtures

**Goal:** give the CODER realistic response shapes without any real personal or medical data.

**Do**
1. For every endpoint in the table in `docs/health-portal.md` that E4 uses, save one real response.
2. Replace every value by a synthetic one of the same type and similar length: names become `Mari Maasikas`, `Juhan Tamm`; personal codes become `48001010001`, `61501010002`, `61701010003`; dates keep their format; free text becomes `Lorem ipsum`. Keep keys, nesting, array lengths (trim arrays longer than 3 to 3) and `null`s exactly.
3. Save them as `services/health/testdata/<endpoint-name>.json`, using the endpoint names from E4 section "Endpoints". `health-history-item` needs three files, one per kind: `health-history-item.examination.json`, `.ambulance.json`, `.epicrisis.json`.
4. Make sure the ids that link documents survive the rewriting: an entry of `health-history.json` must carry the id that `record` needs, and `quicklinks.json` the id that `certificates` needs.
5. Keep the certificate fixture close to its real size (about 90 KB) — E4 needs it to test the result limit.
6. A second person reads every fixture file before it is committed.

## Output

`docs/measurements.md` with one section per task: date, what was sent, what came back, the conclusion in one sentence. Then update the "not measured" list in `docs/architecture.md`.

| If E0-T1 shows | Then |
| --- | --- |
| data endpoints refuse a mismatched header | E3-T21 (simplify identity verification) becomes worth doing |
| they serve the session's subject regardless | nothing changes; the code already verifies at the start of every call |
| they serve the header's person | **stop and tell the owner**: the header, not the session, selects the person, and the identity model must be revisited |

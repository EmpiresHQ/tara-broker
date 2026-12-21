# Development plan: tara-brokerd

This plan turns `docs/architecture.md` into tasks. Read the architecture first; this plan does not repeat its reasoning, only what to build and in what order.

## Who does what

Three kinds of executor appear in the task tables:

| Executor | Meaning |
| --- | --- |
| **CODER** | The implementing model (DeepSeek 4.1 Flash). Gets one task at a time. |
| **SENIOR** | A stronger model or the owner's lead agent. Does tasks that need judgement or touch the live portals, and reviews every CODER task before it is merged. |
| **HUMAN** | The owner. Needed where a phone, a password or a production change is involved. |

A task marked CODER contains everything needed to do it: files, signatures, behaviour, tests and the command that proves it is done. If something is missing, that is a defect of the plan, not an invitation to guess.

## Rules for the CODER

These rules apply to every task. A task may add to them, never relax them.

1. **Do exactly one task per session.** Read `docs/plan/contracts.md` and the task. Do not start the next task.

   **Work test-first: Red, Green, Refactor.** Every task is done in this order, and not in any other:
   1. **Red.** Write the test functions the task lists — all of them, with real assertions — and only the empty declarations (types, function signatures with a body that returns zero values) needed to make the package compile. Run the task's test command. The new tests must **fail**, and fail on their assertions — not on a compile error and not on a panic. A new test that passes at this point tests nothing: fix the test.
   2. **Green.** Write the implementation, in small steps, running the tests after each step, until every test passes. Change a test in this phase only if the test itself contradicts the task text; say so in the commit message.
   3. **Refactor.** With the tests green, tidy the code (names, duplication, long functions). Run the tests again. Do not add behaviour that no test asks for.

   The commit message records it: after the first line, a line `RED:` with the names of the tests that failed before the implementation existed, and a line `GREEN:` with the final output line of `go test`. If you cannot make a listed test fail first (for example because an earlier task already implemented the behaviour), write that under `RED:` instead of pretending.
2. **Use the types and names in `contracts.md` exactly as written.** Do not rename, reorder parameters, add methods or change signatures. If a signature seems wrong or insufficient, stop and follow rule 10.
3. **Touch only the files the task lists** under "Files". Creating other files, or editing files of another package, is not allowed unless the task says so. Two files are always allowed: `docs/plan/QUESTIONS.md` (rule 10), and `export_test.go` in the package the task works on (test-only hooks).
4. **The old code is gone from the tree.** The earlier command-line version lived under `mvp/` and was removed by the owner's decision; never recreate that directory. When a task points you to one of its files, read it from history: `git show 52c62b3:mvp/<path>`.
5. **Never contact a real portal, and never use the network.** No request to `tara.ria.ee`, `govsso.ria.ee`, `minu.terviseportaal.ee`, `emta.ee` or any other internet host, from code, tests or the shell. Tests use the fakes: `tara/taratest` and `testutil/fakeportal`. A test may open a listener on `127.0.0.1` (`httptest.NewServer`) where a task says so; that is not "the network". Work with `GOPROXY=off`: every module you need is already in the module cache (E1-T3). If a build asks for a download, stop and follow rule 10.
6. **No new dependencies.** Use only the exact modules in contracts §1. E17-T2a may record the already approved scard pin and checksum from a SENIOR-prepared offline module cache. No `go get`, network or other module changes. Missing metadata means rule 10.
7. **Every task ends with all of these passing**, run from the repository root:
   ```
   gofmt -l . | grep -v '^mvp/'      # must print nothing
   go vet ./...
   go test -race -count=1 ./...
   sh scripts/check-imports.sh
   ```
   (the last line from E1-T2 onward) plus the task's own acceptance command. Do not mark a task done if any of them fails. Do not delete, skip or weaken a test to make it pass.
8. **Tests must not sleep for real time longer than 2 seconds in total per test.** Use the injected `Clock` (contracts section 2) for anything that waits. With the fake clock use only the three patterns of E3-T3: `AdvanceUntil` (something must eventually happen as time passes), `Never` with a frozen clock (something must not happen yet), and reading a field for an exact value. Never count timer firings.
9. **No panics for expected conditions, no `log.Fatal` outside `cmd/`, no global mutable state, no `init()` functions.**
10. **When blocked or unsure, stop.** Append an entry to `docs/plan/QUESTIONS.md` (task ID, what is unclear, the options you see) and end the session without committing partial work to the task branch. A wrong guess costs more than a question.
11. **One task = one commit** on a branch named `task/<ID>` (for example `task/E2-T3`). The commit message starts with the task ID. Do not push to `master`, do not merge.
12. **Secrets never go into logs, errors or test output**: cookie values, agent tokens, passwords, personal codes, portal response bodies.

## Review gate

Every CODER commit is reviewed by SENIOR before merge. The reviewer checks: the diff touches only listed files; signatures match `contracts.md`; the acceptance commands pass; tests actually assert the behaviour in the task (not just "no error"); the commit message has believable `RED:` and `GREEN:` lines, and — as a spot check — one listed test really fails when the reviewer breaks the code it covers. Only then is `task/<ID>` merged into `master`.

## Stages and milestones

The work is five stages. A stage ends with a milestone that a human can observe.

| Stage | Epics | Milestone |
| --- | --- | --- |
| 0. Facts | E0 | `docs/measurements.md` exists; fixtures exist in `services/health/testdata/` |
| 1. Foundation | E1, E2, E3-T1, EM-T1, EM-T2 | New module layout builds; the store passes its tests, including "second open fails"; the two interfaces (`tara.Broker`, `tara.Client`) and their fakes exist |
| 2. Core and edges, in parallel | E3, E4, EM-T3, E5, E6 | `go test ./...` logs in to the fake portal, switches identity, refreshes, recovers after a simulated restart; the health plugin passes the conformance suite; the router and the dashboard pass their tests against `FakeBroker` — all with no network |
| 3. Daemon for real | E7 | The end-to-end test joins the real parts; then the owner logs in to the real Terviseportaal from the dashboard and an agent reads data through MCP; the MVP processes are stopped |
| 4. Second portal | E8 | e-MTA works against the same contract |

Stage 0 runs in parallel with stages 1 and 2. The core does not wait for it: it is built on the identity check that is correct whatever the measurements show. Three things do wait: the health projections (E4-S1 onward) need the fixtures of E0-T8; E4-T2 is accepted after E0-T3; the rehearsal E7-T6 needs E0-T2.

## Mocks and the two seams

The code has two interfaces at which a part can be replaced by a fake, and the plan uses both so that parts are built and tested independently:

| Seam | Real | Fake | Who is tested with the fake |
| --- | --- | --- | --- |
| `tara.Broker` | `*tara.Core` | `taratest.FakeBroker` | `router`, `dashboard` |
| `tara.Client` | the core's client | `taratest.FakeClient` | every service plugin (a portal of a ministry or agency) |

Every active portal must pass `taratest.CheckProvider` and, from E20, `taratest.CheckPortal`. Provider packages use `authntest.CheckProvider` with a scripted `authn.Runtime`. The router and dashboard keep FakeBroker. See [the plugin contract](../service-contract.md).

## Epics

| Epic | File | Executor | Depends on |
| --- | --- | --- | --- |
| E0 Measurements and fixtures | [E0-measurements.md](E0-measurements.md) | SENIOR + HUMAN | — |
| E1 Repository layout | [E1-layout.md](E1-layout.md) | CODER; T3 SENIOR | — |
| E2 Store | [E2-store.md](E2-store.md) | CODER | E1 |
| E3 Core | [E3-core.md](E3-core.md) | CODER | E2; T6 needs EM-T2 |
| EM Mocks and conformance | [EM-mocks.md](EM-mocks.md) | CODER | T1, T2: E3-T1. T3: E4-T1 |
| E4 Health service | [E4-health.md](E4-health.md) | CODER; S1 SENIOR | EM-T2; EM-T3 before T2; E0 fixtures and S1 for T4 onward; T12 (integration test) needs E3 |
| E5 Router (MCP) | [E5-router.md](E5-router.md) | CODER | E2, EM-T1, E4-T1 |
| E6 Dashboard | [E6-dashboard.md](E6-dashboard.md) | CODER | E2, EM-T1 |
| E7 Daemon, packaging, cutover | [E7-daemon.md](E7-daemon.md) | CODER, then SENIOR + HUMAN | E3, E4 (through T12), E5, E6; T6 needs E0-T2 |
| E8 e-MTA | [E8-emta.md](E8-emta.md) | SENIOR first | E7 |

Inside an epic, tasks are done in the order listed. Epics whose dependencies are met can proceed in parallel, on separate task branches.

One linear order that always works: E1 → E2 → E3-T1 → EM-T1 → EM-T2 → E3-T2 … T20 → E4-T1 → EM-T3 → E4-T2, T3 → E6 → E5 → E4-S1, T4 … T12 → E7-T1 … T5 → E7-T6, T7 → E7-T8 → E8.

## Task format

Every task has the same parts:

- **Goal** — one sentence.
- **Files** — the only files you may create or change.
- **Do** — numbered steps.
- **Tests** — the test functions to write **first** (Red), each with what it must assert.
- **Accept** — the command that must pass.
- **Do not** — things that are tempting and wrong for this task.

## Deliberately out of this plan

- The Windows application and the stdio proxy (deferred by the owner).
- Raw reads (an agent fetching a declared path directly). Health has typed tools for everything it reads; raw reads are added only if a later service needs them.
- TLS. The listeners bind to localhost or a Tailscale address.

## Other documents

- [contracts.md](contracts.md) — every shared type, constant, table and error code. The single source of truth for names.
- [../service-contract.md](../service-contract.md) — what a service plugin and the core guarantee each other, and how a plugin is tested.
- [../diagrams.md](../diagrams.md) — diagrams of the application.
- `QUESTIONS.md` — created by the first CODER that needs it.

## After E9: the queue

The owner adds work here; it is done in this order, one task at a time.

1. [E10-permissions.md](E10-permissions.md) — read and write access of a token, editing a token.
2. [E11-fines.md](E11-fines.md) — the plugin for `hoiatustrahv.politsei.ee` (warning fines from traffic cameras), measured 2026-12-15. An agent that opens a fine confirms it as received (owner, 2026-12-15); paying is not declared.
3. [E12-eesti.md](E12-eesti.md) — the plugin for `www.eesti.ee`, measured 2026-12-15: Andmejälgija and the personal page (registers, documents, vehicles, real estate, health insurance, tax debt), read through the portal's own proxies. Only the person: no company operations for now (owner, 2026-12-15). The mailbox did not answer and is left out.
4. [E13-tool-permissions.md](E13-tool-permissions.md) — a token limited to chosen tools of a service, each with read or write access (owner, 2026-12-15; replaces the E10 rule "no finer level").
5. [E14-install.md](E14-install.md) — a one-link install: an agent installs and sets up everything from one page (macOS through Homebrew, Linux through a download, no Windows yet), `agents install` asks about people (issue #1, owner 2026-12-15).
6. [E15-updates.md](E15-updates.md) — updates of the daemon: Linux installs signed releases itself at 04:00, macOS reports the brew command (owner, 2026-12-15).
7. [E16-cli-login.md](E16-cli-login.md) T1 and T2 merged. Control socket and CLI are the baseline.
8. [E18-catalog.md](E18-catalog.md) — generated constructors and authentication interfaces.
9. [E19-login-runner.md](E19-login-runner.md) — common runner, owner contact record (v4), dashboard and paired socket/CLI upgrade.
10. [E16-cli-login.md](E16-cli-login.md) T3a–T3h — agent login and one-time viewer, MayLogin (v5). The original T3 is retired.
11. [E20-session-policy.md](E20-session-policy.md) — durable bounds (v6), authorization, conformance and scaffolding.
12. [E17-id-card.md](E17-id-card.md) — T1a, T2a–c, T3a–d, T4. Reconnect eligibility (v8) follows v7 (dashboard favorites).
13. [E21-eperearstikeskus.md](E21-eperearstikeskus.md) — native patient login, reads and doctor messages.
14. [E22-dokobit-perearst24.md](E22-dokobit-perearst24.md) — approved browser integration and patient conversations with writes. Senior, 2026-12-20: E22's coder rows run before E21's, because E21-T2/T3a wait on open item O1 and E22 needs nothing from E21.
15. [E8-emta.md](E8-emta.md) remains later. E23 settings and eID Easy are deferred.
16. Senior, 2026-12-20: the owner has no ID card yet. E17-T4, E21-T8a and E21-T8b are deferred until the owner has one. The other E21 rows, E21-T9 included, run without them.
17. [E24-registry-booking.md](E24-registry-booking.md) — booking free (by referral) and paid appointments in the digital registry, the owner's booking e-mail on the Contacts page (owner, 2026-12-21). Runs now: T1–T3 first, T5 after the first owner booking (T4).

In E16–E22 each numbered CODER heading, including its letter suffix, is one commit. Use the assigned epic's common rules and wire tables as part of that row. The focused command supplements rule 7. A pending package is excluded from discovery and forbidden in releases. Evidence gates belong to SENIOR with the owner. Never transmit a real doctor message as a test. Only the owner may initiate the first live send.

A measurement needs the owner's own login and is done with the owner.

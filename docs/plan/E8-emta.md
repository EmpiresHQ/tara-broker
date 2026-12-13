# E8. e-MTA

**Executor: SENIOR first.** This epic cannot be given to the CODER yet: how e-MTA logs in and selects a company today is not known. The MVP's e-MTA code (`mvp/internal/tara/services.go`; after E7-T8 removed it: `git show 965cb79:internal/tara/services.go`) is a clue, not a measurement — its login page has since become a JavaScript application.

The purpose of this epic is twofold: a second service, and the first real test of the service contract against a portal it was not designed around.

## E8-T1. Reconnaissance (SENIOR + HUMAN)

Record in `docs/emta-portal.md`, the same way `docs/health-portal.md` was written:

1. The login chain from the start URL to TARA: every hop, method and host. Which request hands over to TARA now that the page is a JavaScript application.
2. What the portal keeps after login: cookies only, or also a token that must be sent in a header and renewed.
3. Session lifetime and how it is extended.
4. How the active company is selected: session state on the server (like Terviseportaal's person), a parameter of each request, or a token per company.
5. The list of companies the person may act for, and what a refusal looks like.
6. The read-only endpoints worth exposing, with their parameters and media types.

## E8-T2. Contract check (SENIOR)

Compare the findings with `docs/plan/contracts.md` and write down every place where the contract does not fit. Likely candidates, each with the change it would need:

| If e-MTA … | Then the contract needs |
| --- | --- |
| needs a POST of its own before TARA | a hook in `Service`: extra login steps before the TARA page (the MVP had `ReachTARA`) |
| keeps a token besides cookies | service-specific credentials stored with the session (a `credentials` column and a way for the service to read and rotate them through `Client`) |
| selects the company per request | a second identity mode: `Current` has no "wanted actor" argument, so it cannot be made to fit. The core would validate the wanted company against the cached actors, set `op.Subject` to it without any switch or read-back, and the plugin would derive the company parameter from `op.Subject` |
| renews by a request other than GET | `Endpoint.Method` to allow `POST` for state-changing, non-agent endpoints |

Contract changes are made in `contracts.md` first, reviewed, then implemented in `tara` with tests against an extended fake portal. Only after that:

## E8-T3 onward. The service (CODER)

SENIOR writes these tasks in the format of E4 once T1 and T2 are done: endpoints table, session methods, identity, tools, fixtures.

**Rule for this epic:** whenever the plugin contract changes (a new method, a new identity mode, a new rule), the same change is made in the same commit series to `docs/service-contract.md`, `docs/plan/contracts.md`, `taratest.FakeClient`, `taratest.FakeBroker` and `taratest.CheckProvider`, and the health plugin must still pass the suite.

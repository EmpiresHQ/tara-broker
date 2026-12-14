# E4. Health service

**Executor: CODER**, with one SENIOR task (S1). Packages `service` and `services/health`: the first real service plugin. Read `docs/service-contract.md` first: it is the contract this package implements.

T1 to T3 need no fixtures. T4 onward need the fixtures from E0-T8 and the projection specification from E4-S1; if `services/health/testdata/` is empty, stop after T3.

How the plugin is tested (see "Testing a plugin" in the service contract):

- tool handlers: unit tests with `taratest.FakeClient` and `taratest.NewOp` — no core, no fake portal;
- the whole plugin: `taratest.CheckProvider` (EM-T3) in `services/health/conformance_test.go`, extended by every task that adds a tool;
- one integration file, `services/health/integration_test.go`, that runs the plugin through a real `tara.Core` against `testutil/fakeportal`. It is its own task, E4-T12, done after E3-T20; no earlier task of this epic uses the core.

Order within the epic: T1, then EM-T3, then T2, T3, S1, T4 … T11, T12.

Facts about the portal are in `docs/health-portal.md`. Where this file and that one disagree about a path, media type or status, that one wins — report the difference in `QUESTIONS.md`.

## Endpoints

`health.Service.Endpoints()` returns exactly this table. `Origin()` is `https://minu.terviseportaal.ee` unless overridden for tests.

| Name | Method | Path | Query | Agent | State | Accept header to send |
| --- | --- | --- | --- | --- | --- | --- |
| `token-info` | GET | `/sso/token-info` | | no | no | `*/*` |
| `refresh` | GET | `/sso/refresh` | | no | yes | `*/*` |
| `current-user` | GET | `/api/auth/current-user` | | yes | no | `*/*` |
| `switch` | PUT | `/api/auth/current-user` | | no | yes | `*/*` |
| `representatives` | GET | `/api/auth/representatives` | `type` | no | no | `*/*` |
| `appointments` | GET | `/api/appointments` | | yes | no | `*/*` |
| `referrals` | GET | `/api/referrals` | | yes | no | `*/*` |
| `prescriptions` | GET | `/api/prescriptions` | `startDate`, `endDate`, `requestTypes` | yes | no | `application/vnd.health-portal.prescription.list+json; version=4.0; charset=utf-8` |
| `health-history` | GET | `/api/health-history` | `startFrom`, `dateTo` | yes | no | `*/*` |
| `health-history-item` | GET | `/api/health-history/{id}` | | yes | no | depends on `kind`, see T5 |
| `immunizations` | GET | `/api/immunizations` | | yes | no | `*/*` |
| `immunization-recommendations` | GET | `/api/immunizations/recommendations` | | yes | no | `*/*` |
| `dental-benefit` | GET | `/api/benefits/dental-benefit` | | yes | no | `*/*` |
| `dental-prosthesis-benefit` | GET | `/api/benefits/dental-prosthesis-benefit` | | yes | no | `application/vnd.health-portal.benefits.dental-prosthesis-benefit+json;version=1.0` |
| `blood-type` | GET | `/api/dashboard/blood-type` | | yes | no | `*/*` |
| `quicklinks` | GET | `/api/dashboard/quicklinks` | | yes | no | `*/*` |
| `practitioner` | GET | `/api/settings/practitioner` | | yes | no | `application/vnd.health-portal.practitioner.details+json; version=2.0;charset=utf-8` |
| `contact-details` | GET | `/api/settings/contact-details` | | yes | no | `*/*` |
| `ehic` | GET | `/api/settings/european-health-insurance-card` | | yes | no | `*/*` |
| `work-incapacity` | GET | `/api/work-incapacity` | | yes | no | `application/vnd.health-portal.work.incapacity.list+json; version=2.0; charset=utf-8` |
| `work-ability` | GET | `/api/work-ability` | `startDate` | yes | no | `application/vnd.health-portal.work.ability.list+json; version=2.0; charset=utf-8` |
| `dental` | GET | `/api/dental` | | yes | no | `*/*` |
| `dental-visits` | GET | `/api/dental/visit` | | yes | no | `*/*` |
| `health-certificate` | GET | `/api/health-certificates/{id}` | | yes | no | `application/vnd.health-portal.health-certificate.details+json;version=1.0;charset=utf-8` |

Deliberately not declared, so that no tool can reach them: bank accounts, consents, health-data-access, related persons, patient lookup, the digital registry, and every POST.

---

## E4-T1. Package `service`

**Goal:** the types of contracts section 7.

**Files:** `service/service.go`, `service/service_test.go`. Delete `service/doc.go` after moving its comment.

**Do:** declare `Tool`, `Handler`, `Provider`, and `DecodeArgs`. `DecodeArgs`: trim spaces; empty or `null` becomes `{}`; decode with a `json.Decoder` that has `DisallowUnknownFields()`; after decoding, a second `Decode` call must return `io.EOF` (no trailing data); any failure returns `tara.Errf(tara.CodeBadRequest, "invalid arguments")`. Go's decoder matches field names without regard to case and accepts `null` for any field; close both gaps before decoding into `v`: decode the object once into `map[string]json.RawMessage`, and reject it if any value is `null` or any key is not exactly the `json` tag name of a field of `v` (read the tags with `reflect`). Required fields and value ranges are checked by each handler after `DecodeArgs`.

**Tests:** `TestDecodeArgsEmpty`, `TestDecodeArgsUnknownField`, `TestDecodeArgsTrailingData`, `TestDecodeArgsWrongType`, `TestDecodeArgsWrongCase` (`{"Service":"x"}` for a field tagged `service`), `TestDecodeArgsNullValue`.

**Accept:** `go test -race -count=1 ./service/`

## E4-T2. Service skeleton and session methods

**Goal:** `health.Service` implementing `tara.Service` and `tara.IdentityService`, with no tools yet.

**Files:** `services/health/service.go`, `services/health/endpoints.go`, `services/health/identity.go`, `services/health/service_test.go`. Delete `services/health/doc.go` after moving its comment.

**Do**
1. ```go
   type Options struct {
   	Origin string // "" means "https://minu.terviseportaal.ee"
   }
   func New(opt Options) *Service
   ```
   `Name()` is `"health"`, `Title()` is `"Terviseportaal"`. `LoginStart()` is `Origin + "/sso/login?redirect_uri=" + url.QueryEscape(Origin+"/toolaud/et/") + "&ui_locales=et"`. `LoginHosts()` returns nil.
2. `endpoints.go`: the table above as a `[]tara.Endpoint`, and a map from endpoint name to the Accept header.
3. A private helper every method and tool uses:
   ```go
   // get performs a GET on a declared endpoint and returns the body of a 2xx answer.
   // personalCode is sent as x-upp-personal-code unless it is "".
   func get(ctx context.Context, c tara.Client, endpoint string, pathArgs map[string]string, q url.Values, personalCode string) ([]byte, error)
   // getWithAccept is get with the Accept header given by the caller instead of
   // the endpoint table. get calls it with the table's value.
   func getWithAccept(ctx context.Context, c tara.Client, endpoint string, pathArgs map[string]string, q url.Values, personalCode, accept string) ([]byte, error)
   ```
   Status mapping, used everywhere in this package:

   | Status | Returned error |
   | --- | --- |
   | 200–299 | none |
   | 401, 403 | `tara.ErrMaybeExpired` |
   | 404 | `tara.Errf(tara.CodeResourceDenied, "not found")` |
   | 429 | `tara.Errf(tara.CodeUpstream, "rate limited")` |
   | anything else | `tara.Errf(tara.CodeUpstream, "unexpected status %d", status)` |

   The error never contains the response body.
4. `Liveness` does **not** use `get`'s status mapping, because here a 401 means something else. It calls `c.Do` for `token-info` itself: 401 → `tara.ErrExpired` (this endpoint is what confirms expiry); 403 → `tara.ErrMaybeExpired`; other non-2xx → `CodeUpstream`; an error from `Do` is returned unchanged. Then parse `{"expiresAt":<unix seconds>}`; a zero or missing value is `CodeUpstream`.
5. `Refresh`: `get(refresh)`; then `Liveness`; return its expiry.
6. `CompleteLogin`: `Current` (below) gives the principal; `Liveness` gives the expiry.
7. `Current`: `get(current-user)` **without** a personal code. Parse `idCode`, `name`, `representationTypes`. Empty `idCode` → `CodeUpstream`. Return `tara.Actor{ID, Name, Kind: "person", Relation: first representation type or ""}`.
8. `Switch(id)`: PUT endpoint `switch` with header `Content-Type: application/vnd.health-portal.current-user.put-request+json;version=1.0;charset=utf-8`, `Accept: */*` and body `{"id":{"root":"1.3.6.1.4.1.28284.6.2.2.1","extension":"<id>"}}` built with `encoding/json`.

   | Outcome | Result |
   | --- | --- |
   | 2xx | `SwitchApplied, nil` |
   | 404 | `SwitchDenied, nil` |
   | 400, 406, 415 | `SwitchProtocol, nil` |
   | 401, 403 | `SwitchAmbiguous, tara.ErrMaybeExpired` (the core checks for this error before it treats the outcome as ambiguous) |
   | any other status, or an error from `c.Do` | `SwitchAmbiguous, err` (for a status: `tara.Errf(tara.CodeUpstream, ...)`) |
9. `ListActors`: `Current` first (that is the principal, relation `SELF`), then `get(representatives)` with query `type=TRUST,GRD,CHILD,TRUSTEE,GUARDIAN,MOTHER,FATHER` and the principal's code as personal code. Each entry: id is `idCode`, or `id.extension` when `idCode` is empty; name is `givenName + " " + familyName`; relation is the first element of `types`.

**Tests** — unit tests in `service_test.go` use `taratest.NewFakeClient(health.New(...), false)` (service mode) with `On(...)`:
- `TestEndpointsValid`: `tara.ValidateService` accepts the service.
- `TestLivenessAlive`, `TestLiveness401IsExpired`, `TestLiveness403IsMaybeExpired`, `TestLiveness500IsUpstream`.
- `TestRefreshCallsRefreshThenTokenInfo` (order of `Requests()`).
- `TestCurrentSendsNoPersonalCode`, `TestCurrentEmptyIDCode`.
- `TestSwitchRequest`: content type and body exactly as specified.
- `TestSwitchStatusMapping`: table test for 200, 404, 400, 406, 415, 401, 403, 500, and an error from `Do`.
- `TestListActors`: principal first, children with their relation; the personal-code header is the principal's.
- `TestErrorsCarryNoBody`: a 500 whose body contains `TOPSECRET` → no returned error text contains it.

**Accept:** `go test -race -count=1 ./services/health/`

**Do not** send `x-upp-personal-code` to `/sso/*`. Do not cache the personal code in the service: tools take it from `op.Subject.ID` every time.

## E4-T3. First tools: `whoami`, `appointments`, `referrals`, `prescriptions`

**Goal:** the tool mechanism, proven on four simple tools.

**Files:** `services/health/tools.go`, `services/health/tools_basic.go`, `services/health/tools_basic_test.go`, `services/health/conformance_test.go`.

**Do**
1. `Tools()` returns the tools in a fixed order. `tools.go` holds the list and two helpers:
   ```go
   // fetch GETs an endpoint as the operation's subject and decodes the JSON into v.
   func fetch(ctx context.Context, op *tara.Op, endpoint string, pathArgs map[string]string, q url.Values, v any) error
   // window returns [now - months, now] as "2006-01-02" strings. months is clamped to 1..120.
   func window(now time.Time, months int) (from, to string)
   ```
   `fetch` passes `op.Subject.ID` as the personal code. Invalid JSON → `CodeUpstream`.
2. Tools in this task:

   | Tool | Arguments | Portal call | Result |
   | --- | --- | --- | --- |
   | `whoami` | none | `current-user` | `{"id","name","relation"}` from `op.Subject` plus `"permissions"` and `"roles"` copied from the answer if present |
   | `appointments` | `offset` (integer, optional) | `appointments` | the list envelope of contracts section 7, built by `listResult` |
   | `referrals` | `offset` | `referrals` | list envelope |
   | `prescriptions` | `months` (integer, optional, default 12), `offset` | `prescriptions` with `startDate`, `endDate` from `window`, `requestTypes=SOLD,WRITTEN` | list envelope |

   `listResult` lives in `tools.go`:
   ```go
   // listResult builds the list envelope: items[offset:], as many whole items
   // as fit in max bytes of JSON.
   func listResult(items []any, offset, max int) (map[string]any, error)
   ```
   `max` is `tara.ResultLimit - 2048` (room for the router's envelope). A negative `offset` or one beyond `total` is `tara.Errf(tara.CodeBadRequest, "offset out of range")`. If the item at `offset` does not fit even alone, return `tara.Errf(tara.CodeUpstream, "item too large")` — never an envelope whose `next_offset` equals `offset`. In this task the items are the portal's objects as they are; E4-T4 adds the projection.

3. Each tool has an `InputSchema` written by hand as a JSON string constant, with `"type":"object"`, `"additionalProperties":false`, and a `"description"` on every property. A tool without arguments has `{"type":"object","properties":{},"additionalProperties":false}`.
4. Each handler starts with `service.DecodeArgs` into a private struct.
5. Descriptions say what the data is and whose it is ("for the person the call is made as"). One or two sentences, in English.

**Tests** (handlers called directly with `taratest.NewOp(fakeClient, subject, principal)`): for each tool a happy path (`On(endpoint, 200, body)`; assert the result marshals to the expected JSON and that the recorded request carried `x-upp-personal-code` of the subject and the right `Accept`); `TestPrescriptionsWindow` (`op.Now` is fixed; assert the three query parameters); `TestUnknownArgumentRejected`; `TestToolUsesSubjectNotPrincipal`; `TestListResultPaging` (items that do not fit: `complete` false, `next_offset` set; calling again with that offset returns the rest); `TestListResultBadOffset`, `TestListResultSingleItemTooLarge`.

`conformance_test.go`: `TestConformance` calls `taratest.CheckProvider(t, health.New(health.Options{}), cases, identity)` with one `ToolCase` per tool and an `IdentityCase` built from small hand-written bodies for `token-info`, `refresh`, `current-user` and `representatives`. Every later task adds its tools' cases to this list.

**Accept:** `go test -race -count=1 ./services/health/`

## E4-S1. Projection specification (SENIOR)

**Needs fixtures (E0-T8).** For every tool of T4 to T11, SENIOR adds a section to `docs/plan/E4-projections.md` with: the fixture file(s) it reads; the exact list of `pick` paths to keep; the expected JSON result for the fixture, saved as `services/health/testdata/expected/<tool>.json`; for list tools, what one item is; an `OutputSchema` for the result. The CODER tasks below copy from that file and do not choose fields themselves.

Guideline for SENIOR: keep fields that carry medical or administrative meaning (dates, names of services, diagnoses, codes with display names, validity periods, statuses, and the document ids a follow-up call needs). Drop identifiers of internal systems, repeated copies of the patient's own identity, and empty fields.

## E4-T4. Projection helper

**Needs E4-S1.**

**Goal:** tools return chosen fields, not the portal's JSON.

**Files:** `services/health/project.go`, `services/health/project_test.go`, `services/health/tools_basic.go`, `services/health/tools_basic_test.go`.

**Do**
1. ```go
   // pick returns a copy of v that keeps only the listed paths.
   // A path is dot-separated keys; "items[].name" applies to every element of an array.
   func pick(v any, paths ...string) any
   ```
2. Apply the projections of E4-S1 to the items of `appointments`, `referrals` and `prescriptions`, and set their `OutputSchema`. `whoami` is not a list and is not changed.

**Tests:** `TestPick` (nested objects, arrays, missing keys are skipped, the input is not modified); for each of the three tools `Test<Tool>MatchesExpected` (fixture in, `testdata/expected/<tool>.json` out).

**Accept:** `go test -race -count=1 ./services/health/`

## E4-T5 to E4-T11. Remaining tools, one or two per task

**Needs E4-S1.** Each task follows the pattern of T3 and T4: handler, input schema, output schema, description, unit tests with `FakeClient` using the fixture, the expected-output test, and a new `ToolCase` in `conformance_test.go`. Files for each task: `services/health/tools_<name>.go`, its `_test.go`, `services/health/tools.go` (add to the list), `services/health/conformance_test.go`.

| Task | Tools | Arguments | Portal calls |
| --- | --- | --- | --- |
| T5 | `history` | `months` (default 60), `offset` | `health-history` with `startFrom`, `dateTo`. List envelope |
| T6 | `record` | `id` (string, required), `kind` (`examination`, `ambulance` or `epicrisis`, required) | `health-history-item`; the Accept header depends on `kind`: `application/vnd.health-portal.health-history.details.examination-report+json; version=1.0;charset=utf-8`, `application/vnd.health-portal.health-history.details.ambulance-card+json;version=1.0;charset=utf-8`, `application/vnd.health-portal.health-history.details.epicrisis+json;version=1.0;charset=utf-8`. For this endpoint the handler passes the Accept header itself: it calls `getWithAccept` (defined in E4-T2 next to `get`) instead of `get`. Three `ToolCase`s, one per kind |
| T7 | `immunizations`, `benefits` | none | `immunizations` + `immunization-recommendations`; `dental-benefit` + `dental-prosthesis-benefit` + `blood-type` |
| T8 | `dental`, `work` | `work`: `since` (date `YYYY-MM-DD`, default `2020-01-01`) | `dental` + `dental-visits`; `work-incapacity` + `work-ability` (`since` is sent as the start-date parameter of both; the exact parameter names are in the endpoint table) |
| T9 | `profile` | none | `practitioner` + `contact-details` + `ehic` |
| T10 | `certificates` | `id` (string, optional) | without `id`: `quicklinks`; with `id`: `health-certificate`. Two `ToolCase`s, one per mode |
| T11 | `overview` | none | `current-user`, `practitioner`, `dental-benefit`, `appointments`, `referrals`, `prescriptions` (12 months) |

Rules for all of these tasks:

1. A tool that makes several portal calls returns one object with one key per call. Such a result is not paged: E4-S1 chooses the kept fields so that it fits; if the marshalled result still exceeds `tara.ResultLimit - 2048`, return `tara.Errf(tara.CodeUpstream, "result too large")` and report it in `QUESTIONS.md`. If one call fails with `CodeResourceDenied` (a 404), its key holds `{"error":"resource_denied"}` and the others are still returned. Any other error — including `tara.ErrMaybeExpired` from a 401 or 403 — fails the whole tool with that error.
2. The fields a tool keeps are exactly the `pick` paths listed for it in `docs/plan/E4-projections.md`. Do not add or remove fields.
3. `record` and `certificates` with an `id` return a single document: project it with `pick`; if the projected JSON still exceeds `tara.ResultLimit - 2048`, return `tara.Errf(tara.CodeUpstream, "document too large")` and report the case in `QUESTIONS.md`. Never cut a document.
4. The `record` id is passed as the path argument unchanged; the client escapes it (contracts section 5).
5. `profile` must not include bank accounts or consents (their endpoints are not declared).
6. Every tool has a test `Test<Tool>MatchesExpected` (fixture in, `testdata/expected/<tool>.json` out). The size limit and the "not the raw body" rule are checked by the conformance suite.

**Accept (each task):** `go test -race -count=1 ./services/health/`

**Do not** add tools that are not in the tables. Do not add an argument that names a person: the person is always `op.Subject`.

## E4-T12. Integration test with the real core

**Needs E3-T20 and E4-T11.**

**Goal:** the plugin, the real core and the fake portal work together.

**Files:** `services/health/integration_test.go`.

**Do:** build a `tara.Core` with `health.New(health.Options{Origin: portal.URL})`, `Transport: portal.Transport()`, `TARABase: portal.TARAURL`, `GovSSOHost: "govsso.test"`, `Clock: portal.Clock`, and a store in a temporary directory. Tests: `TestLoginAndDiscovery` (log in on the fake; the principal, the expiry and the discovered children are right), `TestToolAsPrincipal` and `TestToolAsChild` (`Run` the `whoami` handler; the fake's subject and the `x-upp-personal-code` header are the child's in the second), `TestExpiredSession` (`Expire` on the fake; a `Run` ends `not_connected`).

**Accept:** `go test -race -count=1 ./services/health/`

## E4-T13. `history` hands `record` its arguments ready-made

**Needs E4-T12.**

**Why:** a live agent listed the history and then failed five times in a row to read one entry. `history` gave the id as an object with `root` and `extension`, and `record` wanted the standard padded Base64 of `root_extension`. A language model cannot be trusted to encode Base64. Any slip went to the portal, which answered 400, and the agent saw `upstream_failure`. The description of `record` also named the kind for three themes only, while the real portal has more (`ANALYSIS`, `OPERATION`, `HOSPITAL_TREATMENT`, `IMMUNIZATION`).

**Goal:** an agent copies two strings from a `history` item into `record` and never builds or encodes anything.

**Files:** `services/health/tools_history.go`, `services/health/tools_record.go`, their tests, `services/health/testdata/expected/history.json`, `docs/plan/E4-projections.md`. Other tests that read ids from `history` are updated to match.

**Do:**

1. In every `history` item, after the projection, replace the `id` object with two strings:
   - `record_id`: standard padded Base64 (`base64.StdEncoding`) of `id.root + "_" + id.extension`;
   - `record_kind`: `examination` for the theme `DIAGNOSTIC_REPORTS`, `ambulance` for `AMBULANCE`, `epicrisis` for every other theme, including themes this code has never seen.

   The `id` object itself is not returned. An item whose `id` is missing, or whose `root` or `extension` is not a non-empty string, gets neither field and is still listed.
2. `record`: when the portal answers 400 to `health-history-item`, the tool ends with `bad_request` and the text `unknown id: pass record_id of a history item unchanged`. Every other status keeps its present code. Do this in the record tool only; `fetch` and the other tools are not changed. The id is never put into the error text.
3. Descriptions and schemas: `history` says that `record_id` and `record_kind` of an item are the arguments of `record`. The `id` and `kind` properties of `record` say "the `record_id` (the `record_kind`) of a history item, unchanged"; the Base64 recipe and the theme table leave the description.
4. `docs/plan/E4-projections.md`: the `history` and `record` sections say the same; regenerate `expected/history.json` by hand from the fixture.

**Tests:** `TestHistoryRecordArguments` (the three fixture items carry the exact `record_id` and the kinds `examination`, `epicrisis`, `ambulance` according to their themes; no item has an `id` key); `TestHistoryUnknownTheme` (an item with the theme `ANALYSIS` gets `epicrisis`); `TestHistoryItemWithoutID` (missing `id`, empty `root`, numeric `extension`: the item is listed without both fields); `TestRecordFromHistory` (the `record_id` and `record_kind` of a history item, passed unchanged, make the fake client see the right path and Accept header); `TestRecordUnknownID` (a 400 from the portal ends `bad_request` with the text above, and the id is not in the error); `TestRecordOtherStatus` (a 500 still ends `upstream_failure`).

**Accept:** `go test -race -count=1 ./...`

## E4-T14. The core lets a service declare a POST endpoint

**Needs E4-T13.**

**Why:** the owner decided on 2026-12-14 that the broker is not read-only as such: what an agent may do is governed by its token. The first need is a search that the portal serves by POST (free appointment times). It changes nothing on the portal.

**Files:** `tara/check.go`, `tara/types.go` (the comment of `Endpoint.Method`), `tara/check_test.go`, `docs/plan/contracts.md` (the same comment).

**Do:** `ValidateService` accepts the method `POST` next to `GET` and `PUT`. A `POST` endpoint may be `AgentReadable`; the rule that a `PUT` endpoint is not agent-readable stays, and so does the rule that an endpoint is not both agent-readable and state-changing. Nothing else in the core changes: the client already sends the declared method and the request body.

**Tests:** `TestValidateAcceptsPOST` (a service with an agent-readable POST endpoint is valid), `TestValidateRejectsOtherMethods` (`DELETE`, `PATCH`, `post`, empty), `TestValidateRejectsStateChangingAgentReadablePOST`, `TestClientSendsPOSTBody` (through the fake portal or `httptest`: the method, the body and the Content-Type header of the request reach the server as given; an endpoint that is not declared is still refused).

**Accept:** `go test -race -count=1 ./tara/...`

## E4-T15. Digiregistratuur: find a service, a provider and a free time; list the bookings

**Needs E4-T14.**

**Goal:** an agent can answer "when can I see an eye doctor in Tallinn" and "what appointments do I have". It cannot book: no booking endpoint is declared.

**Measured on the real portal on 2026-12-14** (the fixtures are synthetic copies of these answers):

| Endpoint name | Request | Accept | Fixture |
|---|---|---|---|
| `digital-registry-services` | `GET /api/digital-registry/services`, query `requestType=ALL`, `excludePaid=false`, optional `searchTerm` | `application/vnd.health-portal.digital-registry.service.list+json; version=2.0; charset=utf-8` | `digital-registry-services.json` |
| `digital-registry-providers` | `GET /api/digital-registry/service-provider-county`, query `serviceCodeContains=<code>` | `*/*` | `digital-registry-providers.json` |
| `digital-registry-slots` | `POST /api/digital-registry/slots/search`, JSON body below, `Content-Type: application/json` | `application/vnd.health-portal.slots.search.response+json; version=5.0; charset=utf-8` | `digital-registry-slots.json`, `digital-registry-slots.empty.json` |
| `digital-registry-appointments` | `GET /api/digital-registry/appointments`, query `dateFrom`, `dateTo` (`YYYY-MM-DD`) | `application/vnd.health-portal.digital-registry.appointments-history+json; version=1.0; charset=utf-8` | `digital-registry-appointments.json` |

The three GET requests carry `x-upp-personal-code` like every other endpoint. The POST carries no such header; the person is in the body. The portal answered 400 to a slot search whose filter lacked `timeRange`, `onlyBookableSlots` or `weekdays`, so all ten filter keys are always sent.

The body of the slot search, exactly:

```json
{
  "personalCode": "<the subject's id>",
  "filter": {
    "providerRegCodes": [], "practitionerNames": [], "countyCodes": [],
    "serviceCode": "AOF001",
    "dateFrom": "2026-12-14", "dateTo": "2027-04-14",
    "payorCode": "ORG",
    "timeRange": "RANGE_ALL", "onlyBookableSlots": false, "weekdays": []
  },
  "pageable": {"pageNumber": 1, "pageSize": 100}
}
```

`payorCode` is `ORG` (free of charge only) or `ALL` (paid too). `timeRange` is `RANGE_ALL`, `RANGE_7_12`, `RANGE_12_17` or `RANGE_17_22`. The portal's page double-encodes the search term of the services request: it applies `encodeURIComponent` and then encodes the query. Do the same: the value given to the client is `strings.ReplaceAll(url.QueryEscape(term), "+", "%20")`.

**Files:** `services/health/endpoints.go`, `services/health/tools_registry.go`, `services/health/tools_registry_test.go`, `services/health/tools_basic.go` and its test (the `appointments` tool), `services/health/tools.go` (registration), `services/health/testdata/expected/*.json` for the new tools, `docs/plan/E4-projections.md`, `docs/health-portal.md` (replace the "Blocked" note on digital-registry with what was measured). Tests that list the tool names are updated.

**Do**

1. Declare the four endpoints, all `AgentReadable`, none `StateChanging`. No other digital-registry path is declared: not `dr-appointments/create`, `create-held`, `change`, not `appointments/cancel`.
2. Tool `services`: arguments `{"query": string, optional}`. A query shorter than 3 characters (after trimming) or longer than 64 is `bad_request`; no query lists everything. Returns the list envelope; an item is `{"code", "name"}`. Description: the specialities and services that can be booked through the national registry; the `code` is the argument of `providers` and `slots`.
3. Tool `providers`: arguments `{"service": code, required}`. The code must match `^[A-Z0-9]{3,12}$`, else `bad_request`. Returns the list envelope; an item is `{"provider": {"reg_code", "name"}, "county": {"code", "name"}, "referral_required": bool}` taken from `provider.regCode`, `provider.names.et`, `county.ehak`, `county.names.et`, `service.referralRequired`. Description says that `county.code` and `provider.reg_code` are arguments of `slots`.
4. Tool `slots`: arguments, no other key accepted:
   - `service` (required, same pattern);
   - `from`, `to`: `YYYY-MM-DD`; default today and today plus 4 months by `op.Now`; `from` not before today, `to` not before `from`, the window at most 12 months, else `bad_request`;
   - `counties`: up to 20 strings matching `^[0-9]{1,4}$`; `providers`: up to 20 strings matching `^[0-9]{8}$`;
   - `include_paid`: bool, default false (`ORG`); true is `ALL`;
   - `time_of_day`: `any` (default), `morning`, `afternoon`, `evening` for the four ranges in the order above;
   - `only_bookable`: bool, default false;
   - `weekdays`: up to 7 of `MONDAY` … `SUNDAY`, sent as given;
   - `page`: integer from 1, default 1.

   `pageSize` is always 100. The result is one object: `{"items": [...], "total": <pageable.totalSize>, "page": <pageable.pageNumber>, "has_next": <pageable.hasNext>, "result_type": <resultType>}`. An item is `{"time": effectiveTime, "practitioner": "<givenName> <familyName>", "provider": {"reg_code", "name"}, "place": location.displayName, "payor": payor.code, "cost": payor.cost (kept as the portal sent it, null included), "bookable": isBookable}`. The slot id and the practitioner id are not returned. If the projected result is larger than the list limit, items are dropped from the end and `has_next` is true. The description says: `result_type` other than `ORIGINAL_QUERY` means the portal found nothing for the filter and answered something wider; `payor` `ORG` is free of charge, `PAT` is paid by the patient; this tool searches and cannot book.
5. Tool `appointments` changes: arguments `{"months_back": 0..60, default 12; "months_ahead": 0..24, default 12}`, nothing else. It makes two calls and returns one object keyed by endpoint name, like the other tools that make several calls: `{"appointments": <the result of /api/appointments as today, unprojected>, "digital-registry-appointments": [...]}`. An item of the second list is `{"time": effectiveTime, "practitioner": "<performerNameGiven> <performerNameFamily>", "place": locationName, "address": address.streetAddressLine + ", " + address.city (parts that are null or empty are left out), "service": serviceDefinition, "status": status}`. `idRoot`, `idExtension`, `patientId` and the priority fields are not returned. The description says that bookings made through the national registry are in the second list, past and future.
6. A portal status other than 200 keeps the codes the other tools give. A 400 of the slot search is `bad_request` with the text `the portal refused this search` (the agent's filter was wrong, not the portal broken).
7. `overview` keeps calling `/api/appointments` only; it is not changed.
8. `docs/plan/E4-projections.md` gets a section per new tool and the changed `appointments`; expected results are written by hand from the fixtures.

**Tests:** `TestServicesAll`, `TestServicesQuery` (the fake client sees `searchTerm` exactly `silma%20arst` for the query `silma arst`, and the Accept header), `TestServicesQueryTooShort`; `TestProviders` (exact projection of the fixture), `TestProvidersBadCode`; `TestSlotsDefaults` (the body the fake client receives equals the JSON above byte for byte for a fixed `op.Now` and subject, the method is POST, no `x-upp-personal-code` header, the Accept and Content-Type headers), `TestSlotsAllArguments` (every argument reaches the body), `TestSlotsProjection` (exact result for the fixture; no `id` anywhere in it), `TestSlotsEmpty` (the empty fixture: no items, `total` 0, `result_type` `WITH_PAID`), `TestSlotsRejects` (table: `from` in the past, `to` before `from`, window over 12 months, bad county, bad provider, 21 counties, unknown `time_of_day`, bad weekday, `page` 0, an unknown key), `TestSlotsPortal400` (`bad_request` with the text above), `TestSlotsPortal500` (`upstream_failure`); `TestAppointmentsBoth` (two calls, exact result, the window in the query for a fixed `op.Now`), `TestAppointmentsRejects`; `TestNoBookingEndpoints` (no declared endpoint has a path containing `create`, `change` or `cancel`, and the only POST endpoint is `digital-registry-slots`); the conformance suite (`taratest.CheckProvider`) still passes with the new tools.

**Accept:** `go test -race -count=1 ./...`

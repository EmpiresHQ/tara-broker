# E12. Plugin `eesti`: the state portal eesti.ee

**Executor: CODER**, three tasks. Portal: `https://www.eesti.ee`. The plugin reads who asked for the owner's data in the state registers (Andmejälgija), the blocks of the portal's personal page (population register, identity documents, driving licence, vehicles, real estate, health insurance, tax debt). Only the person who logged in: no company is listed, switched to or read (owner, 2026-12-15: no company operations for now; the company routes measured below are kept for later). Other agencies are read only through eesti.ee's own proxy routes: the cookies go to `www.eesti.ee` and nowhere else.

## Measured (2026-12-15, with the owner's login through a throwaway build)

**Login.** `GET /timur/oauth2/authorization/govsso` (no query; with a `callback_url` the portal answers 400) → `govsso.ria.ee/oauth2/auth` → `govsso.ria.ee/login/init` → `tara.ria.ee/oidc/authorize` → the TARA page → … → `govsso.ria.ee/login/taracallback` → `govsso.ria.ee/consent/init` → `www.eesti.ee/timur/authenticate`. The core completed it unchanged. Cookies afterwards: `JWTTOKEN` (path `/`) and `SESSION` (path `/timur`).

**Session.**
- `GET /timur/jwt/userinfo` → 200 `{"acr","authMethod","authenticatedAs","currentTimestamp"(seconds),"firstName","fullName","lastName","hash","loggedInDate"(ms),"loginExpireDate"(ms),"personalCode":"EE<11 digits>","govsso":{"sessionId","expiration"(seconds)},"representedParty":{"id":int,"type":"CITIZEN"|"BUSINESS","code":"EE…"}}`. Without a valid session: **400 with an empty body**.
- After login: `loginExpireDate` is 30 minutes ahead, `govsso.expiration` 15 minutes ahead.
- `GET /timur/jwt/extend-jwt-session` → 200, empty body, **a new `JWTTOKEN` cookie; the old token stops working at once**. Afterwards both times are full again (1800 s and 900 s).
- `POST /timur/oauth2/refresh/govsso` with an empty body → 200; not needed after an extend.
- `GET /timur/jwt/representable-parties` → 200 `[{"id":int,"type":"CITIZEN"|"BUSINESS","code":"EE<11 digits>"|"EE<8 digits>","name"}]`: the person and the companies they may represent.
- `POST /timur/jwt/select-representable-party-by-code` with `{"code":"EE…"}` → 200, empty body, a new `JWTTOKEN`; `userinfo.representedParty` is then that party. An unknown code → **400**, empty body, nothing changes.

**Andmejälgija** (cookie only; headers `Accept-Language` and `X-Correlation-Id: <random UUID>`):
- `GET /andmejalgija/api/v1/data-systems` → `[{"key","etValue","enValue","ruValue","available":bool, "subsystems"?: […]}]`, 23 registers.
- `GET /andmejalgija/api/v1/usages?dataSystemCodes=<keys joined with commas>` → `{"findUsageResponses":[{"logTime":"2026-01-31T12:00:00","receiver","infoSystemCode","action"}],"failedResponseDataSystems":[key…],"partiallyLoadedSystems":[key…]}`. All 23 keys in one request took a few seconds and returned 323 rows; one register was reported in `failedResponseDataSystems`. Works for a company too. Filtering by date is done by the page, not by the server.

**Personal page**, all `GET` under `/api`, header `Accept-Language: et`, cookie only:
- `/api/xroad/v3/rr/kodanik/info` → `{"firstName","lastName","personalCode","address","birthDate":"YYYY-MM-DD","citizenship","email","phone","children":[{"firstName","lastName","personalCode"}]}`
- `/api/xroad/v3/politsei_ja_piirivalveamet/kodanik/dokumentide_loetelu` → `[{"forename","surname","gender","personalCode","typeCode":"PASSPORT",…,"dateOfBirth","validFrom":null|date,"validTo":date,"documentNumber","statusCode":"ACTIVE","statusText":"Kehtiv","typeText":"Eesti kodaniku pass"}]`
- `/api/xroad/v2/liiklusregister/kodanik/juhilubade_loetelu` → `[{"forename","surname","typeCode":"JUHILUBA","licenseNumber","category","specialConditions":null,"validFrom","handedOverAt","validTo","statusCode":"ACTIVE","statusText","typeText"}]`
- `/api/xroad/v2/liiklusregister/kodanik/soidukite_loetelu?size=100` → `[{"registryNumber","vehicleBrand","vehicleModel","vehicleColor","buildYear":int,"vehicleCategory":"M1","bodyType","engineType","engineCapacity","enginePower","transfer":"0","stolen":"0","address","ownershipCode":"OWNER","ownerName","ownershipText","vehicleCategoryText"}]`
- `/api/xroad/v2/kinnistusraamat/kodanik/kinnistud_loetelu?size=100` → `[{"propertyNumber":int,"cadastres":[{"number","address"}],"link"}]`
- `/api/xroad/v2/haigekassa/kodanik/info` → `{"doctorName","doctorCode","insured":bool,"insuredText"}`
- `/api/xroad/v2/haigekassa/kodanik/euroopa_ravikindlustuskaart` → `{"documentNumber","address","countryCode","statusCode":"NOT_VALID"|…,"validFrom","validTo","firstName","lastName","personalCode","subStatusCode","addressData":{…},"statusText","subStatusText"}`
- `/api/xroad/v2/haigekassa/kodanik/hambaravi_jaak` → `{"insured":bool,"benefitTypeCode","remainingAmount":{"amount":float,"currency"},"totalAmount":{…},"startDate","endDate"}`
- `/api/xroad/v2/digilugu/kodanik/tervisetoendid` → `[{"typeCode","decisionTypeCode","statusCode","validFrom","validTo","restrictionCodes":[],"decisionTypeText","restrictionTexts":[],"statusText","typeText"}]`
- `/api/xroad/v1/tkis/kodanik/tvhtoend` → `{"abilityScope":"FULL","abilityPeriodStartDate","abilityPeriodEndDate","untilPensionAge":bool,"requestTime","firstName","lastName","idCode","partialOrAbsentAbility":bool}`
- `/api/xroad/v2/notar/kodanik/tehingute_loetelu` → `[]` (no element was seen)
- More person routes (second measurement, same day): `/api/xroad/v2/haigekassa/kodanik/proteesiravi_jaak` (the shape of `hambaravi_jaak`); `/api/xroad/v2/haigekassa/kodanik/konto` → `{"typeCode","accountNumber"}`; `/api/xroad/v2/haigekassa/kodanik/tvl_loetelu?fromDate&toDate&size` → an array (empty for the owner, no element seen; the arguments are required); `/api/xroad/v1/vpt?date=YYYY-MM-DD` → `{"keha":{"kood","teade"},"paring":{"kood","millal"}}` (tax debt at the Tax and Customs Board; without `date` → 500).
- **Company routes**, all `GET`, answer only while the session represents a company (`BUSINESS`); under the person they answer 403 (`dashboard/v2/*`, employer routes) or 401 (`obligations`):
  - `/api/dashboard/v2/legal-entities/{regCode}` → the company card (name, status, address, EMTAK, board, representatives, beneficiaries, capital, foundedDate).
  - `/api/dashboard/v2/vehicles` → `{"roadVehicles":[…],"watercrafts":[…]}`; `/api/dashboard/v2/properties` → `{"propertyCount","properties":[…]}`; `/api/dashboard/v2/business-viability` → ratios and sector data.
  - `/syndmusteenused/business-event-service-etk-api/obligations?startDate&endDate&limit&offset` → items with `authority`, `authorityCode`, `title`, `type`, `frequency`, `status`, `dueDate`, `integrationUrl`, `infoUrl`.
  - `/syndmusteenused/employee-related-operations/api/v1/tookeskk/work-inspection` → `{"regCode","riskAssessment":{"status","url"},"representativeRoles":[{"code","status"}]}`.
  - `/syndmusteenused/activity-licences-api/v1/activity-licences/status-counts` → `{"counts":{"PENDING","VALID","SUSPENDED"},"failedPartServices":[…]}`.
  - `/api/xroad/v2/haigekassa/ettevotja/ootel_toovoimetuslehte_arv` → `{"pendingIncapacityCount":int}`; `/api/xroad/v3/notar/ettevotja/tehingute_loetelu` → `{"items":[…],"notification"}`.
  - The opposite case: `/syndmusteenused/business-event-service-etk-api/obligations/summary?startDate&endDate` answers **only under the person** (200, obligation counts per represented company) and 403 under a company.
- **A `kodanik` request under a company session answers 200 with the person's own data**, byte for byte the same as under the person: the portal does not scope those routes, so the plugin must.
- Left out: the mailbox (`/bff-api/pk2-eestiee/v1/…`, 503/504 every time), the Police photo (`/api/xroad/v2/politsei_ja_piirivalveamet/kodanik/pilt`, ~740 kB of base64), prescriptions (the health plugin has them), life events and the calendar of dates (nobody asked), `dashboard/v2/agriculture-counts` and `eits-obligation` (empty), the rolebinding statistics (500 under the person). Guessed `xroad` paths of other agencies answer 404: the portal exposes only the routes above.
- The date format of `startDate`/`endDate` and `fromDate`/`toDate` was not recorded; send `YYYY-MM-DD` (the format of `vpt`) and treat a 400 on these requests as `bad_request` naming the argument, not as an expired session.

## Decisions (SENIOR)

- Identity: only the person who logged in (`Relation: "SELF"`, `Kind: "person"`). `Actor.ID` is the code **without** the `EE` prefix, so a person has the same id here as in the health plugin. The plugin does not implement `tara.IdentityService`: no listing of companies, no switch (owner, 2026-12-15). Since the portal could still hold a company as the represented party (switched in a browser), every tool first reads `userinfo` and, when `representedParty.type` is not `CITIZEN`, answers `bad_request: eesti.ee is acting as a company in this session; switch back to yourself on the portal` and reads nothing else.
- Tools return the portal's fields under English snake_case names, values unchanged. No tool changes anything on the portal; `Write` is false everywhere.
- The mailbox is not in this epic: it did not answer. It is the next measurement.

---

## E12-T1. Package `services/eesti`: session and identities

**Files:** `services/eesti/` (new: `service.go`, `endpoints.go`, `identity.go`, their tests, `testdata/`), nothing else. Model the layout, the endpoint declarations and the tests on `services/health` (`service.go`, `endpoints.go`, `identity.go`). `scripts/check-imports.sh` and `docs/plan/contracts.md` already list the package.

**Do**

1. `Name() "eesti"`, `Title() "eesti.ee"`, `Origin() "https://www.eesti.ee"` with an `Options.Origin` override, `LoginStart() origin + "/timur/oauth2/authorization/govsso"`, `LoginHosts() nil`.
2. Endpoints of this task: `userinfo` `GET /timur/jwt/userinfo`; `extend` `GET /timur/jwt/extend-jwt-session` (`StateChanging`). None is agent readable.
3. A helper reads `userinfo` and returns the parsed answer: 200 with a `personalCode` that is `EE` + 11 digits → ok; 400, 401, 403 → `tara.ErrExpired`; anything else, or JSON that does not parse → an error with code `upstream_failure` that never contains the body. The expiry is the earlier of `loginExpireDate` (milliseconds) and `govsso.expiration` (seconds).
4. `CompleteLogin`: the helper → `Actor{ID: code without "EE", Name: fullName, Kind: "person", Relation: "SELF"}` and the expiry. `Liveness`: the helper → the expiry. `Refresh`: `GET extend` (any status but 200 → 400/401/403 is `tara.ErrExpired`, the rest `upstream_failure`), then the helper → the expiry.
5. A second helper for the tools of T2 and T3: the `userinfo` helper, then `representedParty.type` must be `CITIZEN`, otherwise the `bad_request` of the Decisions.
6. Test data is synthetic: `MARI MAASIKAS`, `EE48001010001`.

**Tests:** `TestCompleteLogin` (id without `EE`, the earlier of the two expiries, both orders), `TestCompleteLoginRefused` (400 → an error, not a principal), `TestLivenessExpired` (400 → `ErrExpired`), `TestRefreshExtendsThenReads` (the order of the two requests; the new expiry), `TestRefreshExpired`, `TestActingAsCompanyRefused` (a `BUSINESS` represented party → the `bad_request`, no further request), `TestNotAnIdentityService` (the service does not implement `tara.IdentityService`), `TestErrorsNeverCarryTheBody`.

**Accept:** `go test -race -count=1 ./services/eesti/` and `sh scripts/check-imports.sh`

## E12-T2. Tools of Andmejälgija and `whoami`; the daemon registers the plugin

**Files:** `services/eesti/tools.go`, `services/eesti/tools_tracker.go`, tests, `testdata/`, `services/eesti/endpoints.go`, `services/eesti/conformance_test.go` (as health has), `daemon/daemon.go` (the provider after `fines`), the daemon tests that count providers.

**Do**

1. Endpoints, agent readable: `data_systems` `GET /andmejalgija/api/v1/data-systems`; `usages` `GET /andmejalgija/api/v1/usages` with the query `dataSystemCodes`. Both requests carry `Accept-Language: en` and `X-Correlation-Id` with a fresh random UUID (version 4, from `crypto/rand`).
2. `whoami` `{}` → `{"personal_code","name"}` from `userinfo` (make that endpoint agent readable), the code without `EE`.
3. `registers` `{}` → `{"registers":[{"code","name","available"}]}`; `name` is `enValue`.
4. `data_use` `{"registers": [string]?, "from": "YYYY-MM-DD"?, "to": "YYYY-MM-DD"?, "exclude_receiver": string?, "limit": int?}`:
   - `registers` empty or missing: `GET data_systems` first and use every key with `available` true. Given: each must match `^[a-z0-9_]{1,80}$`, at most 40, otherwise `bad_request`.
   - `from` defaults to 90 days before today, `to` to today (dates in `Europe/Tallinn`; use the clock the op gives or `tara.RealClock{}`); `from` after `to` → `bad_request`. `limit` defaults to 200, 1–1000.
   - one `GET usages` with the keys joined by commas; keep the rows whose `logTime` date is within `from`…`to`, drop rows whose `receiver` contains `exclude_receiver` (case-insensitive) when given, sort newest first, cut to `limit`.
   - answer `{"items":[{"time","receiver","register","register_name","action"}],"total": <rows in the period before the cut>,"failed_registers":[…],"partial_registers":[…]}`; `register_name` is the English name when `data_systems` was read in this call, otherwise "".
   - 400, 401, 403 → `tara.ErrMaybeExpired`; another status or a body that is not the expected JSON → `upstream_failure`.
   The description: "Who asked for your data in the state registers (Andmejälgija), newest first. Not every register reports; `failed_registers` names the ones that did not answer this time."

**Tests:** conformance (`taratest.CheckProvider`), `TestWhoami`, `TestRegisters`, `TestDataUseDefaults` (reads the registers, joins only the available ones, the period of 90 days with a fixed clock), `TestDataUsePeriodAndLimit`, `TestDataUseExcludeReceiver`, `TestDataUseGivenRegisters` (no `data_systems` request), `TestDataUseBadArguments` (each bad argument, nothing sent), `TestDataUseFailedRegisters`, `TestDataUseExpired`, `TestCorrelationIdIsAUUIDAndFresh`, `TestDaemonRegistersEesti`.

**Accept:** `GOPROXY=off go test -race -count=1 ./...` and `sh scripts/check-imports.sh`

## E12-T3. Tools of the personal page

**Files:** `services/eesti/tools_person.go`, tests, `testdata/`, `services/eesti/endpoints.go`, `services/eesti/README.md` (modelled on `services/health/README.md`: what it reads, the tools, what was measured).

**Do**

1. Endpoints, agent readable, each `GET` with the path measured above and `Accept-Language: et`: `person`, `documents`, `licences`, `vehicles` (query `size`), `properties` (query `size`), `insurance`, `ehic`, `dental`, `prosthetics`, `payout_account`, `health_certificates`, `work_ability`, `notary`, `sick_leave` (query `fromDate`, `toDate`, `size`), `tax_debt` (query `date`).
2. Every tool of this task first goes through the second helper of T1.
3. Tools (each `{}`), fields renamed to English snake_case, values unchanged, a missing or null field left out:
   - `person` → name, personal code, address, birth date, citizenship, email, phone, `children: [{first_name,last_name,personal_code}]`.
   - `documents` → `{"documents":[{type,type_text,number,valid_from,valid_to,status,status_text,expires_in_days}],"driving_licences":[{number,categories,valid_from,valid_to,status,status_text,expires_in_days}]}` from two requests; `expires_in_days` is counted from today in `Europe/Tallinn` and may be negative.
   - `vehicles` → `{"vehicles":[{plate,brand,model,colour,year,category,category_text,body,engine,engine_capacity,engine_power,ownership,ownership_text,owner,address,stolen: bool,in_transfer: bool}]}` (`"1"` is true).
   - `real_estate` → `{"properties":[{number,cadastres:[{number,address}],link}]}`.
   - `health_insurance` → `{"insured","insured_text","family_doctor","family_doctor_code","european_card":{number,status,status_text,valid_from,valid_to},"dental_benefit":{type,remaining,total,currency,from,to},"health_certificates":[{type_text,decision_text,status,status_text,valid_from,valid_to,restrictions:[…]}],"work_ability":{scope,from,to,until_pension_age,partial_or_absent}}` plus `"prosthetics_benefit"` (the shape of `dental_benefit`) and `"payout_account":{type,account_number}`, from seven requests. One of them failing with a status that is not 401 or 403 does not fail the tool: that part is left out and its name is added to `"unavailable": […]`.
   - `notary` → `{"transactions": <the portal's array unchanged>}`.
   - `sick_leave` `{"from"?,"to"?}` (default: the last 365 days, `Europe/Tallinn`; `from` after `to` → `bad_request`) → `{"certificates": <the portal's array unchanged>}` with `size=100`. No element was seen.
   - `tax_debt` `{"date"?}` (default today in `Europe/Tallinn`, must be `YYYY-MM-DD`) → `{"answer":{"code","message"},"query":{"code","time"}}` from `keha` and `paring`, values unchanged. Description: "Whether the Tax and Customs Board records a tax debt on the date; `answer.message` is the board's own sentence."
   401, 403 → `tara.ErrMaybeExpired`; 400 on these requests → `tara.ErrMaybeExpired` as well.
4. Test data: one synthetic JSON per endpoint, in the measured shapes, with invented values (`MARI MAASIKAS`, `48001010001`, car `123ABC`, passport `KX0000000`).

**Tests:** per tool one test of the projection with exact values, `TestPersonToolsRefuseCompanySession` (every tool of this task: a `BUSINESS` `userinfo`, no further request), `TestDocumentsExpiresInDays` (fixed clock; a past date is negative), `TestVehiclesFlags`, `TestSickLeavePeriod`, `TestTaxDebtDefaultsToToday` (fixed clock; the exact query), `TestTaxDebtBadDate` (nothing sent), `TestHealthInsurancePartFails` (one 502 → the part in `unavailable`, the rest present), `TestHealthInsuranceExpired` (403 → `ErrMaybeExpired`), `TestNoWriteEndpoints` (the only non-GET-like endpoint of the package is `extend`).

**Accept:** `GOPROXY=off go test -race -count=1 ./...` and `sh scripts/check-imports.sh`


---

## Additions (SENIOR, 2026-12-15, answers to the coder's questions on E12-T2)

These override the task texts above where they differ.

1. **The status mapping follows `docs/service-contract.md`.** The T1 rule "400, 401, 403 → `tara.ErrExpired`" was wrong for 403. E12-T2 may also change `services/eesti/identity.go`, `services/eesti/service.go` and their tests (including E12-T1's `TestLivenessExpired`) to make it right:
   - **`Liveness`, `CompleteLogin`, `Refresh`** (the session helper on `userinfo` and `extend`): 400 → `tara.ErrExpired` (the measured answer of eesti.ee's own session check when the session is dead: an empty 400; contract rule 9), 401 → `tara.ErrExpired`, 403 → `tara.ErrMaybeExpired`, anything else → `upstream_failure`.
   - **The tool helper** (`userinfo` read at the start of a tool): 400, 401, 403 → `tara.ErrMaybeExpired`.
   - **The data requests of the tools** (Andmejälgija, the personal page): 401, 403 → `tara.ErrMaybeExpired`; 400 → `upstream_failure`, as the contract says, except where a task names a 400 as a `bad_request` of an argument. This replaces "400, 401, 403 → `tara.ErrMaybeExpired`" in E12-T2 and "400 on these requests → `tara.ErrMaybeExpired` as well" in E12-T3.
   - `taratest.CheckProvider` runs in full, nothing skipped.
2. **No `Accept-Language` from the plugin.** The core sets `Accept-Language: et,en;q=0.8` on every request and that is enough: Andmejälgija returns the Estonian, English and Russian names in one answer anyway, and the personal page was measured with Estonian. Drop the header from E12-T2 step 1 and E12-T3 step 1; `tara/client.go` is not changed. `X-Correlation-Id` stays.
3. **E12-T3 may also edit `services/eesti/tools.go`**, only to add the new tools to what `Tools()` returns (the tool literals live in `tools_person.go`, for example a `personTools()` helper that `Tools()` appends).
4. **`person` returns `first_name` and `last_name`** separately, values unchanged, instead of one `name` (the portal has two fields; the plugin does not join them).
5. **`health_insurance` `unavailable`** lists the endpoint names of E12-T3 step 1 (`insurance`, `ehic`, `dental`, `prosthetics`, `payout_account`, `health_certificates`, `work_ability`).
6. **E12-T3 may also edit `daemon/daemon_test.go`**, only to update `TestDaemonRegistersEesti` to the new counts of endpoints and tools and the full list of tool names.

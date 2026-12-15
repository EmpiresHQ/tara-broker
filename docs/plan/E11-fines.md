# E11. Plugin `fines`: warning fines from traffic cameras

**Executor: CODER**, two tasks. Portal: `https://hoiatustrahv.politsei.ee` (Politsei- ja Piirivalveamet, "Hoiatustrahvide portaal").

## Measured (2026-12-15, with the owner's login through a throwaway build)

- Login: `GET /autentimisele` → `autentimine.smit.ee/oauth/authorize` → `autentimine.smit.ee/login` → `tara.ria.ee/oidc/authorize` → the usual TARA page. After the confirmation: `tara.ria.ee/auth/accept` → `tara.ria.ee/auth/consent` → `autentimine.smit.ee/login/callback/tara` → `autentimine.smit.ee/oauth/authorize` → `hoiatustrahv.politsei.ee/tagasi` → **`http://hoiatustrahv.politsei.ee/`** (plain http). The core refused that last hop ("the login chain left the allowed hosts"); with the hop sent as https the login completed.
- The session is one cookie, `SESSION`, on the portal's host.
- `GET /api/user` → 200 `{"valid":true,"msg":null,"data":{"personalCode":"…","name":"…","selectedLanguage":null}}`. Without a session the same 200 with `personalCode` and `name` null.
- `GET /api/trahviteated` → 200 `{"valid":true,"msg":null,"data":{"responseValidationEnum":"OK_NO_DATA","selgitus":null,"eraTrahvidGrupp":{"adressaatNimetus":"…","adresaatKood":"…","adressaatNimi":"…","juriidilineVormEnum":"ERA","info":"Hoiatustrahvid puuduvad","trahvidList":[]},"jurTrahvidGruppList":[]}}`. Without a session: 500.
- The owner has no fines, so **no fine was seen**. What follows is read from the portal's own page code and its translation file (`/locales/et/translation.json`), which is the contract the page renders by:
  - An element of `trahvidList` (the list): `trahviteateNr`, `trahvKinnitamiseAeg` (shown in the "date" column), `trahvStaatusEnum`.
  - `trahvStaatusEnum`: `KATTESAAMATA` (not opened yet; shown as "tasumata", unpaid), `TASUMATA` (unpaid), `LAEKUMISE_OOTEL` (payment under way), `JOUSTUNUD` (not paid in time, the warning not acknowledged yet), `JOUSTUNUD_KINNITATUD` (not paid in time; "may have been handed to a bailiff"), `JOUSTUNUD_TASUTUD` (not paid in time, payment under way).
  - `responseValidationEnum`: `OK_NO_DATA` (measured), and by the translation keys `OK_NOT_ACCEPTED`, `FORBIDDEN`, `BAD_REQUEST`, `INVALID_DATASET`, `CANNOT_SERVE`.
  - One fine, `GET /api/trahviteade/{nr}` (not called yet), fields the page shows: `trahviteateNr`, `trahvStaatusEnum`, `rikkumiseLiikEnum` (`KIIRUS` speeding, `FOOR` red light), `juhtumiAeg`, `juhtumAsukoht`, `kiirusMoodetudFormaaditud`, `kiirusYletatudVahemaltFormaaditud`, `kiirusLubatudFormaaditud`, `trahvisummaFormaaditud`, `soidukRegRiik`, `soidukRegNr`, `markMudel`, `pdfFileExist`, `bdocFileExist`, `paymentEnabled`, and the bank link fields (`coop`, `lhv`, `luminor`, `seb` with their `…RequestUri`, `swedbankInitiateUrl`).
  - **Opening a new fine is an explicit act.** For a fine in `KATTESAAMATA` the page shows nothing but the sentence "By opening this fine notice I confirm that I have received it" and a button; the button sends `PUT /api/trahvkattesaadud` with `{"trahviteateNr": "<nr>"}` and the answer's `data` is the fine. For `JOUSTUNUD` the same with `PUT /api/trahvjoustunud` ("I take note"). What `GET /api/trahviteade/{nr}` returns for a fine that was not opened is not known.
  - Files: `/download/pdf/{nr}/trahviteade.pdf`, `/download/bdoc/{nr}/trahviteade.bdoc`. The page's session timer is 14 minutes.
- Not declared, on purpose: `GET /api/remember/{nr}`, the bank links, the downloads, `/api/check/pdf/…`, `/api/check/bdoc/…`.

## Decisions (SENIOR)

- **An agent that opens a fine confirms it** (owner, 2026-12-15: "we confirm automatically when the agent goes in"). The tool `fine` sends the confirmation the page sends when the fine needs one, and says so in its description and in its answer. It is an ordinary tool, not a write tool of E10: the owner decided that seeing a fine and receiving it are the same thing. Paying is never a tool.
- The page sends every request with `Content-Type: application/json` and `Accept: application/json`, and no CSRF token.
- The plugin has no identity switching: a company's fines come in the same answer as the person's (`jurTrahvidGruppList`), so the only identity is the person who logged in.
- Until a real fine is seen, the plugin passes the portal's own field names of a fine through unchanged instead of renaming them: a wrong guess would silently drop data.

---

## E11-T1. The core sends an http hop of a login as https

**Files:** `tara/check.go`, `tara/check_test.go`, `tara/login.go`, `tara/login_test.go` (or the test file that covers `allowedHop`), `docs/plan/contracts.md` is NOT yours.

**Do:** (a) `ValidateService` no longer refuses a `PUT` endpoint that is `AgentReadable` (the rule "never both `AgentReadable` and `StateChanging`" stays); update the tests of that rule. (b) In `(*loginRun).do`, before the host check: when the request URL's scheme is `http` and the core is not in `AllowInsecureHTTP` mode, change the scheme to `https` (drop an explicit port `:80`). Nothing is ever sent over plain http; the host check then applies to the changed URL as before. In `AllowInsecureHTTP` mode (tests) nothing changes.

**Tests:** `TestLoginUpgradesHTTPRedirect` (a chain whose last redirect is `http://<origin host>/` completes, and the request recorded by the fake transport is https), `TestLoginUpgradedHopStillHostChecked` (`http://evil.example/` fails with "the login chain left the allowed hosts" and no request is sent), `TestLoginHTTPUnchangedInInsecureMode`.

**Accept:** `go test -race -count=1 ./tara/...` and `sh scripts/check-imports.sh`

## E11-T2. Package `services/fines`

**Files:** `services/fines/` (new: `service.go`, `endpoints.go`, `tools.go`, tests, `testdata/`, `README.md`), `daemon/daemon.go` (add the provider after health), `daemon` tests that count providers. `scripts/check-imports.sh` and `docs/plan/contracts.md` already list the package; do not change them.

Model everything on `services/health`: same file layout, same way of declaring endpoints, same conformance test (`taratest.CheckProvider`), same style of tool tests with `taratest.FakeClient`.

**Do**

1. `Name() "fines"`, `Title() "Hoiatustrahvid"`, `Origin() "https://hoiatustrahv.politsei.ee"` (an `Options.Origin` override as health has), `LoginStart() origin + "/autentimisele"`, `LoginHosts() []string{"autentimine.smit.ee"}`.
2. Endpoints: `user` `GET /api/user` (not agent readable; used by the service itself), `fines` `GET /api/trahviteated` (agent readable), `fine` `GET /api/trahviteade/{nr}` (agent readable), `received` `PUT /api/trahvkattesaadud` (agent readable), `noted` `PUT /api/trahvjoustunud` (agent readable). No other endpoint. Every request carries `Accept: application/json`; the two `PUT` also `Content-Type: application/json`.
3. `CompleteLogin`: `GET /api/user`; 200 with a non-empty `data.personalCode` → `Actor{ID: personalCode, Name: name, Kind: "person", Relation: "SELF"}` and expiry now + 14 minutes; anything else → an error with code `upstream_failure` that does not contain the body. `Liveness`: the same request; `personalCode` null or empty → `tara.ErrExpired`; otherwise now + 14 minutes. `Refresh`: the same request and the same answer as `Liveness` (the request itself keeps the session; shortcut: assumed, not measured). The service does not implement `tara.IdentityService`.
4. Tools:
   - `whoami` `{}` → `{"personal_code","name"}`.
   - `fines` `{}` → `{"status": <responseValidationEnum>, "note": <info of the person's group>, "person": {"code","name","fines":[…]}, "companies":[{"code","name","legal_form","fines":[…]}]}`. Every element of `fines` is the portal's object of `trahvidList` unchanged (`json.RawMessage`). A 401, 403 → `tara.ErrMaybeExpired`; a 500 → `tara.ErrMaybeExpired` too (the portal answers 500 without a session); a body that is not the expected JSON → `upstream_failure`.
   - `fine` `{"number": string}` (required, 1–40 characters, only letters, digits and `-`; anything else is `bad_request` and nothing is sent) → `{"confirmed": "" | "received" | "noted", "fine": <the portal's data object unchanged>}`. Steps: `GET fine`. If the answer's `data.trahvStaatusEnum` is `KATTESAAMATA`, or the answer is not valid and names `OK_NOT_ACCEPTED` (in `data.responseValidationEnum` or `msg`), send `PUT received` with the body `{"trahviteateNr":"<number>"}` and return its `data` with `confirmed: "received"`. If the status is `JOUSTUNUD`, send `PUT noted` with the same body and return its `data` with `confirmed: "noted"`. Otherwise return the `GET` data with `confirmed: ""`. At most one `PUT` per call. An answer with `valid` false and any other reason → `bad_request: the portal refused this fine: <the enum word>` (only the enum word, never the body). A 404 → `bad_request: unknown fine number`. 401, 403 → `tara.ErrMaybeExpired`.
   Descriptions say plainly: "Reads the warning fines (hoiatustrahv) of the logged-in person and of the companies they represent. It does not pay." The description of `fine` adds: "Opening a fine that was not opened before confirms to the police that it was received, exactly as the portal's own page does; `confirmed` in the answer says whether that happened." The description of `fines` also lists the six statuses with their meanings from the section above and says that a fine in `KATTESAAMATA` has not been opened by its owner yet, so its details may be unavailable.
5. Test data is synthetic: invented name `MARI MAASIKAS`, code `48001010001`, car `123ABC`; `testdata/fines.empty.json` exactly in the measured shape above, `testdata/fines.json` with one fine for the person and one company (`Näidis OÜ`, `12345678`) with one fine, built from the field names listed above, `testdata/fine.json`, `testdata/fine.unopened.json`, `testdata/fine.not-accepted.json`, `testdata/fine.overdue.json`, `testdata/user.json`, `testdata/user.anonymous.json`.

**Tests:** conformance (`taratest.CheckProvider`), `TestCompleteLogin`, `TestCompleteLoginAnonymous`, `TestLivenessExpired`, `TestFinesEmpty`, `TestFinesWithPersonAndCompany` (raw fine objects pass through byte for byte), `TestFinesWithoutSession` (500 → `ErrMaybeExpired`), `TestFineByNumber` (an opened fine: no `PUT` sent, `confirmed` empty), `TestFineConfirmsReceived` (status `KATTESAAMATA`: exactly one `PUT` to `/api/trahvkattesaadud` with the exact body and header, the answer is the `PUT` data), `TestFineConfirmsReceivedOnNotAccepted`, `TestFineNotesOverdue` (`JOUSTUNUD` → one `PUT` to `/api/trahvjoustunud`), `TestFineRefused` (`FORBIDDEN` → `bad_request` with the word, no `PUT`), `TestFineBadNumber` (no request sent), `TestFineUnknown`, `TestOnlyDeclaredEndpoints` (exactly the five endpoints above: nothing for `remember`, a download or a bank), `TestDaemonRegistersFines`.

**Accept:** `GOPROXY=off go test -race -count=1 ./...` and `sh scripts/check-imports.sh`

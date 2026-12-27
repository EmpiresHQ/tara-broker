# E24. Booking appointments in the national digital registry

**Executor: CODER** for T1, T2, T3, T5 and T6; T4 is SENIOR with the owner. Read `contracts.md` and the assigned row. Each CODER row is one branch and one commit under the plan README rules, including all four repository checks in addition to **Accept**. Synthetic fixtures, the injected clock and local fakes only. No live traffic.

Owner, 2026-12-21: the broker books appointments in the digital registry of Terviseportaal, free (by referral, payor `ORG`) and paid (payor `PAT`), and the e-mail the booking needs is a setting of the system that the skill asks the owner to fill in.

## What the portal does (senior, 2026-12-21, from the portal's own front-end and a read-only live search)

- Slot search is the existing `POST /api/digital-registry/slots/search` (Accept `application/vnd.health-portal.slots.search.response+json; version=5.0; charset=utf-8`). The body has an optional top-level `referralId`, the string `"<root>_<extension>"` of a referral (`idRoot`, `idExtension` of the `referrals` tool). **Without it every time that needs a referral comes back with `isBookable: false`; with it the same times are `isBookable: true`** (measured live: six times of one specialist, all false without, all true with).
- Each found slot has `id: {root, extension}`, `effectiveTime`, `practitioner`, `organization`, `payor: {code, cost}`, `location`, `service: {code, displayName}`, `isBookable`.
- Booking is two calls, both `POST`, JSON body, Accept `*/*`, Origin of the portal:
  1. `/api/digital-registry/dr-appointments/create-held` with `{payorCode, serviceCode, slotId: {root, extension}, personalCode, referralId?: {root, extension}}` holds the time. Error codes in the error body's `code`: `ORCA_520` and `FREE_SLOT_NOT_FOUND` mean the time was taken.
  2. `/api/digital-registry/dr-appointments/create` with `{personalCode, slotId: {root, extension}, serviceCode, payorCode, referralId?: {root, extension}, telecom: {mobileCountryCode, mobileNumber, mailto}}` confirms it. `slotId` is the same slot id. `referralId` is sent only for the state-funded payor `ORG`. The answer's `result.id` (`{root, extension}`) is the new appointment.
- The portal's own form requires a phone (country code such as `+372` and the rest as digits) and an e-mail. The person's portal profile may have no e-mail, so the broker keeps one.
- The answer shapes of `create-held` and `create` were measured by T4 on 2026-12-23; see "Measured by T4" below.

## E24-T1. Store the owner's booking e-mail

**Goal** — The owner contact gets an e-mail, edited on the dashboard's Contacts page.

**Files:** `store/schema.go`, `store/store.go`, `store/contacts.go`, `store/contacts_test.go`, `store/identities.go`, `dashboard/contacts.go`, `dashboard/contacts_test.go`, `dashboard/templates/contacts.html`, and the schema-version assertions in `store/schema_test.go`, `store/service_list_test.go` and `store/store_test.go`.

**Do**

1. Schema v9: `ALTER TABLE owner_contact ADD COLUMN email TEXT NOT NULL DEFAULT ''`. One more entry in `steps`, nothing else in `migrate`.
2. `OwnerContact` gets `Email string`. `SaveOwnerContact` stores it with the same revision guard as the phone; `ClearOwnerContact` clears it. `validEmail` in `store/identities.go`: empty, or at most 254 bytes, exactly one `@` with a non-empty local part and a domain that contains a dot, no spaces or control characters.
3. Contacts page: an e-mail field next to the phone, saved with the same form and the same invalid-input handling as the phone. The page says what it is for: "used to confirm appointment bookings".
4. The e-mail is personal data: never in logs, audit or error text.

**Tests:** `TestOwnerContactEmail` (save, read, clear, stale revision refused), `TestOwnerContactEmailInvalid` (table of bad addresses), `TestMigrateV8ToV9` (an existing v8 database keeps its contact and gets an empty e-mail), dashboard `TestContactsEmail` (form round trip, invalid value shows the error and keeps the old value).

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./dashboard && sh scripts/check-imports.sh`

**Do not** add a new page or a new table.

## E24-T2. Give service tools the owner contact

**Goal** — A service tool can read the owner's booking phone and e-mail.

**Files:** `tara/types.go`, `tara/execute.go`, `tara/care.go`, `tara/execute_test.go`, `tara/taratest/client.go`, `docs/plan/contracts.md` (only the `Op` block).

**Do**

1. `tara.Op` gets `Contact OwnerContact` with `type OwnerContact struct{ Phone, Email string }` in `tara/types.go`: the phone and e-mail of `store.OwnerContact` at the time the operation starts; empty strings when unset or when the store cannot be read (a read error is not an operation error).
2. Fill it where `Op` is built in `execute.go` and `care.go`. `taratest` lets a test set it.

**Tests:** `TestOpCarriesOwnerContact` (set, unset, store error → empty).

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... && sh scripts/check-imports.sh`

## E24-T3. Search times by referral and show slot ids

**Goal** — `slots` finds the times a referral makes bookable, and each time carries the id the booking needs.

**Files:** `services/health/tools_registry.go`, `services/health/tools_registry_test.go`, `services/health/tools_basic.go`, `services/health/tools_basic_test.go` (the `referrals` tool: item 3 and its description), `services/health/testdata/` (new synthetic fixtures and the matching `expected/` files).

**Do**

1. `slots` gets an optional `referral_id` argument: the `"<root>_<extension>"` of a referral from the `referrals` tool, both parts non-empty, at most 128 bytes, no control characters. Sent as the body's top-level `referralId`; left out of the body when absent.
2. Each projected slot gets `id` (`"<root>_<extension>"` of the slot) and `service` (code). Missing or non-string id parts are an unreadable answer.
3. `referrals` items get `id` (`"<idRoot>_<idExtension>"`) so an agent passes it on unchanged.
4. Descriptions: `slots` says that times that need a referral are bookable only when `referral_id` is given; `referrals` says to pass `id` to `slots` and `book`.

**Tests:** `TestSlotsReferralBody` (body has `referralId` exactly when given), `TestSlotsReferralInvalid`, `TestSlotsProjectsID`, `TestReferralsProjectID`.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health && sh scripts/check-imports.sh`

## E24-T4. First booking (SENIOR with owner)

The senior books the owner's own appointment with the owner's go-ahead, by the two calls above, with the e-mail from the Contacts page, and records the sanitized answer shapes of `create-held` and `create` (key names and types only, synthetic values) in `services/health/testdata/booking/` and below in this file. The appointment is kept.

### Measured by T4 (2026-12-23, one free booking with a referral, payor `ORG`)

Synthetic copies of the answers are in `services/health/testdata/booking/`.

- `GET /api/settings/patients/lookup` with `x-upp-personal-code` and no query: 200. `result.contacts` held a `PHONE` and no `EMAIL`, so the dashboard e-mail was needed.
- `create-held`: 200, `application/json`. `result.bookingStatusCode` is `HELD`. `bookingDateTime` is the appointment time. `bookingValidUntil`, in local time without a zone, was about 5 minutes after the request, so `create` must follow at once.
- `result.id` of `create-held` is a **new** booking id, not the slot id; its root differs too. `create` still takes the original slot id and answered 200 with only `result.id`, the same id as the hold.
- `GET /api/appointments` lists the booking at once, with `idRoot` and `idExtension` equal to that id, `status: "new"` and `isUpdatable: true`.
- `create` returns no time, place or practitioner. T5 takes them from `/api/appointments` by that id.
- `result.description` (`et`, `en`, `ru`; only `et` was filled) holds the clinic's binding terms: arrival, lateness, the cancellation deadline and the fee for a missed visit. T5 must return it, and the agent must tell the owner.
- For this free time `amount`, `paymentInstructions`, `bankAccountsInfo` and `referenceNumber` were null. A paid time (`PAT`), the error answers and the lifetime of an abandoned hold are **not measured**.

The three questions T4 left open are settled in T5: `ToolCase.Hold` in the conformance suite, `TestBookingEndpoints`, and a projection of `/api/appointments` without `patientId`.

## E24-T5. Book a time

**Goal** — An agent with write access books a free or paid time.

**Files:** `services/health/tools_booking.go`, `services/health/tools_booking_test.go`, `services/health/tools.go`, `services/health/tools_registry.go` (shared helpers only), `services/health/endpoints.go`, `services/health/endpoints_test.go`, `services/health/testdata/booking/`.

**Do**

1. Endpoints `dr-create-held` and `dr-create`, `POST`, `StateChanging: true`, `AgentWriteTool: "book"`, `SendOrigin: true`.
2. Tool `book`, write: arguments `slot_id` (required, as from `slots`), `service` (required), `payor` (`ORG` or `PAT`, required), `referral_id` (optional, as from `referrals`). Acts as `op.Subject`.
3. Contact for the booking, as the portal's own form fills it: read `GET /api/settings/patients/lookup` (header `x-upp-personal-code`; its `result.contacts` is a list of `{type, value}`, types `PHONE` and `EMAIL`; new endpoint `patient-lookup`, read-only, for `book` alone). Phone: the first `PHONE` there, else `op.Contact.Phone`. E-mail: the first `EMAIL` there, else `op.Contact.Email`. Neither → refusal before any booking call, with the text "set the booking e-mail (or phone) on the dashboard's Login details page". The contact values never reach the agent or the logs. The phone is split into `mobileCountryCode` `+372` and the rest only when it starts with `+372`; any other prefix is refused (other codes are not measured).
4. `create-held`, then `create` with the same slot, service and payor, `referralId` only for `ORG`. A taken time (`ORCA_520`, `FREE_SLOT_NOT_FOUND`) is "the time is taken, search again"; any other failed hold is "the time could not be held; nothing was booked". `create` returns only an id, so the result takes the time, place and practitioner from `/api/appointments` by that id, and the clinic's terms and payment details from the hold. A failure of that last read never hides the booking: the result is marked `incomplete`.
5. Never retry `create`: a failed or unreadable `create` answer is reported as "the booking may or may not exist; check the appointments tool, do not book again".
6. The fixed error texts are listed in `tara/errors.go`; an unlisted text would reach the agent as "invalid request".

**Tests:** `TestBookFreeWithReferral`, `TestBookPaid` (no `referralId`), `TestBookNoEmail` and `TestBookForeignPhone` (no portal call), `TestBookTaken`, `TestBookCreateFailsOnce` (exactly one `create`), `TestBookNeedsWrite`.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health && sh scripts/check-imports.sh`

## E24-T6. Teach the skill to book

**Files:** `skills/tara-broker/SKILL.md`.

**Do** — Add a short booking section: find the referral (`referrals`), search with its `id` as `referral_id` (`slots`), book with `book`; paid times use payor `PAT` and need no referral. Before the first booking, if `book` answers that the e-mail is missing, ask the owner to set it on the dashboard's Contacts page and give the dashboard address; do not ask for the e-mail in chat. Always tell the owner the time, place and doctor before booking and book only after they agree.

**Accept:** `GOPROXY=off go test -race -count=1 ./skills ./agents && sh scripts/check-imports.sh`

## Later

Change (`POST /api/digital-registry/dr-appointments/change`) is not in this epic.

Cancel is the `cancel_appointment` tool. The protocol was read from the portal's own front-end on 2026-12-24 and measured live on 2026-12-27 with one paid time, booked and cancelled minutes later:

- `POST /api/digital-registry/appointments/cancel` with `{personalCode, appointmentId}`, where `appointmentId` is the string `"<root>_<extension>"` that `book` and `appointments` return as `id`.
- `GET /api/digital-registry/appointments/{id}` with query `statusCode` and header `x-upp-personal-code` returns one appointment.
- The portal offers cancelling only while the appointment is `isUpdatable`, and not less than 24 hours before it. Error codes: `IS_NO_LONGER_EDITABLE`, `APPOINTMENT_NOT_EDITABLE` (only the clinic can cancel) and `RECURRING_APPOINTMENT_NOT_EDITABLE`.
- Measured: the answer is `204` with an empty body, and the appointment is gone from `/api/appointments` at once. The error codes above are not measured.
- Measured for a paid time (payor `PAT`): the hold lasted 15 minutes; `amount` is a string, `referenceNumber` a string, `paymentInstructions` texts by language, `bankAccountsInfo` an empty list. `description` may hold only white space, and then the clinic's cancellation rule may be in `paymentInstructions`. `create` answers with the id only, as for a free time, and asked for no payment. A filled `bankAccountsInfo` is not measured.
- Cancelling a paid time says nothing about a refund: the clinic's terms decide.

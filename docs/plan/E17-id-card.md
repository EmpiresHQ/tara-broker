# E17. ID-card capability for authentication providers

**Executor: CODER** for T1a–T3d. T4 is SENIOR with the owner. Queue after E20. T1a–T3a may be prepared after E19, T3b needs v7. Read `contracts.md` and the assigned row. Each CODER row is one branch and one commit under the plan README rules, including Red, Green, Refactor and all four repository checks in addition to **Accept**. Use only synthetic fixtures, the injected clock and local fakes. A listed test file may be created. No live traffic.

## Decisions (owner, 2026-12-16)

- GovSSO has a 12 h cap. A portal on another route has its own policy. The owner leaves an Estonian ID or supported residence permit card in a reader on a Linux host. Machines without a reader retain E16. Only explicitly opted-in, previously enrolled services can reconnect automatically after expiry. E17-T1a extends the existing authn placeholder with the Web eID token JSON tags and wire validation.
- PIN1 (4–12 digits) is entered on the dashboard and stored encrypted inside the broker only after a successful card login, using the password-wrapped data key of task 062 (one row in `card_pin` with associated data naming purpose and format version). **Never request, store or use PIN2.** No PIN in plain form in the database, environment, flags, dashboard, socket, agent, audit, logs or errors. Old `<StateDir>/card.pin` is never read or taken over; while it exists the dashboard says PIN1 has to be entered and the old file can be deleted. `card set-pin` stores nothing and fails; `card status` reads nothing from the database and reports no PIN file. No APDU dumps, certificate identifiers, proof payloads or helper stderr. **No agent card login** except the separate `login_with_card` tool (owner, 2026-12-28): an assistant may ask the broker to log in by ID card for a disconnected portal when the card switch is on, an enrolled or eligible owner exists, the token holds a normal grant, the broker and card are unlocked, a usable stored PIN1 exists, one attempt at a time is free and ten minutes have passed after a failure. The tool starts the broker's own card attempt, never unlocks, changes the PIN or switch, chooses another method or enrols anyone, and refuses while the broker or card is locked or suspended.
- A separate Linux/cgo helper uses direct exclusive PC/SC, a fresh verified 3/3 retry count and a durable lock before a single VERIFY. Failed counter reads cannot be inferred from clear PKCS#11 flags. The daemon stays cgo-free. The provider owns challenge and proof format. No signing code in portals.
- SENIOR supplies the pinned dependency offline, a build host with pcsc-lite headers and reviewed offline profile references before T2. No live hardware in CODER tasks.

### The TARA exchange (from TARA-Login v1.12.1)

1. Start through the selected TARA binding (GovSSO or SMIT) and follow approved redirects to `GET https://tara.ria.ee/auth/init?login_challenge=…` (200). The page must contain `form#idCardForm`; otherwise the card is not offered: stop before touching the card. Take the `_csrf` value from the page.
2. `POST /auth/id/init`, empty body, headers `Accept: application/json`, `X-CSRF-TOKEN: <csrf>`, `Origin: https://tara.ria.ee`, `Referer: <the auth/init URL>` → 200 `{"nonce":"…"}` (44–128 characters). The nonce lives 5 minutes and is single use.
3. The proof (Web eID `web-eid:1.0`, ES384): `digest = SHA-384( SHA-384("https://tara.ria.ee") || SHA-384(nonce as sent, UTF-8) )`, signed with the authentication key (EC P-384); the signature is `r || s`, each left-padded to 48 bytes (96 bytes).
4. `POST /auth/id/login`, `Content-Type: application/json`, same headers, body:
   `{"authToken":{"unverifiedCertificate":"<base64 DER>","algorithm":"ES384","signature":"<base64 96 bytes>","format":"web-eid:1.0","appVersion":"https://github.com/EmpiresHQ/tara-broker"},"extensionVersion":"none","nativeAppVersion":"tara-cardsign <version>","statusDurationMs":"0"}`
   → 200 `{"status":"COMPLETED"}`. 400 (bad state, nonce or proof), 403 (session or CSRF), 500 (server, OCSP) are failures of the attempt.
5. `POST /auth/accept` with the form body `_csrf=<csrf>` and on through the redirects: this is the provider’s `finishTARA`, followed by the shared completion path.

### Helper contract

`tara-cardsign -lock-file FILE` with helper protocol version 2. Reads one JSON line on stdin `{"origin":"…","nonce":"…","pin":"…","version":2}`; the PIN1 is carried only in this request, never as an argument, environment value or file. Writes one JSON line on stdout: `{"certificate":"<base64 DER>","signature":"<base64 96 bytes>"}` or `{"error":"<code>"}`, exit 0 or 1. Codes: `no_reader`, `no_card`, `card_busy`, `unsupported_card`, `locked_by_us` (lock file present), `pin_tries_low` (counter not exactly 3, or unreadable), `wrong_pin`, `card_removed`, `bad_request` (including a missing or invalid PIN value), `internal`. A helper of the old protocol version 1 is refused cleanly and card login is not offered. Nothing else ever reaches stdout or stderr: no APDU, no PIN, no certificate subject.

Order: check the lock file (present → `locked_by_us`, no card access at all); read and validate the request (version 2, origin `https://…` without path, nonce 44–128 characters, PIN 4–12 digits); then all card work inside one exclusive connection (`SCARD_SHARE_EXCLUSIVE`) and one transaction (`BeginTransaction`/`EndTransaction`): connect, detect the profile by ATR and application select (IDEMIA, Thales; else `unsupported_card`); read the authentication certificate; read the PIN1 retry counter (must succeed and be 3); **write the lock file and fsync it and its directory**; VERIFY PIN1 once; compute the digest of E17's step 3; sign with the authentication key; convert to `r || s` 96 bytes and verify it locally with the certificate's public key; **only then remove the lock file**; output. Any card error after the lock file was written leaves it. PIN bytes are zeroed after use where Go allows.

APDUs: port the sequences of RIA's libelectronic-id at commit `97cb1344101ddb3d2f40752f200bde3e48e2486c` (`src/electronic-ids/pcsc/EIDIDEMIA.cpp`, `EIDThales.cpp`, `PcscElectronicID.hpp`): application select, authentication certificate file, PIN retry counter, VERIFY, security environment and signature for the authentication key. Put the source file and line of each APDU in a comment next to it (MIT licence: keep its copyright notice in `cmd/tara-cardsign/NOTICE`).

Include `EstEIDThales.hpp` for the Estonian profile. Confirm the authentication certificate is P-384 before verification. A wrong PIN leaves two attempts. Removal, reset, protocol error, timeout or crash after lock acquisition leaves automation suspended. A separate shared OS guard serializes unlock with signing. The durable marker is independent of that guard.

---

## E17-T1a. Implement one issuer-bound proof

**Goal** — Run TARA card login against a fake signer only.

**Files:** `authn/authn.go`, `authn/authn_test.go`, `tara/broker.go`, `tara/broker_test.go`, `tara/card.go`, `tara/card_test.go`, `tara/login_runtime.go`, `tara/login_runtime_test.go`, `tara/login.go`, `tara/login_test.go`, `providers/govsso/bind.go`, `providers/govsso/bind_test.go`, `providers/govsso/card.go`, `providers/govsso/card_test.go`, `testutil/fakeportal/login.go`, `testutil/fakeportal/login_test.go`, `daemon/identity_test.go`, `services/eesti/portal_test.go`, `services/fines/portal_test.go`, `services/health/portal_test.go`.

**Do**

1. Implement CardSigner, Options.Card and CardServices. Restrict proof to an offered local card and eligible owner or automatic attempt. Pin origin to configured TARA base and recheck cancellation, deadline and generation immediately before the single signer call. Move to verifying. Return fixed codes only.
2. In govsso implement steps 1–5 using the same jar. Cap card JSON at 64 KiB. Fake login verifies exact digest and signature with a test certificate, binds nonce to session and consumes once. No payload retry on server or OCSP error.

**Tests:** `TestIDCardLogin` connects with synthetic P-384 key. `TestIDCardDigest` checks fixed digest with padded nonce. `TestIDCardNoFormNoSign` checks zero calls. `TestIDCardSignOnce` gets one call on 400. `TestIDCardHeaders` verifies CSRF, Referer, Origin and content types. `TestIDCardNoSigner` checks no offer. `TestIDCardCancelBeforeSign` prevents signing. `TestOriginPinned` rejects redirect substitution.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./providers/govsso ./testutil/... && sh scripts/check-imports.sh`

**Do not** give a portal a signer or allow arbitrary digest input.

## E17-T2a. Guard the helper protocol and transaction

**Goal** — Prove the lock and failure behavior independently of chip profiles.

**Files:** `cmd/tara-cardsign/main.go`, `cmd/tara-cardsign/main_test.go`, `cmd/tara-cardsign/card.go`, `cmd/tara-cardsign/card_test.go`, `cmd/tara-cardsign/lock.go`, `cmd/tara-cardsign/lock_test.go`, `cmd/tara-cardsign/stub.go`, `cmd/tara-cardsign/stub_test.go`, `go.mod`, `go.sum`, `scripts/check-imports.sh`.

**Do**

1. Use the one approved scard pin per §1, Linux cgo build constraints and a stub elsewhere printing the Linux-only sentence and exiting 2. Add -protocol reporting 2 without card access. Implement bounded strict line I/O and allowlisted errors.
2. Implement the helper contract above over a scripted transport interface with ATR, transaction and transmit. No real profile accepted until T2b. Open private regular files without following symlinks. Use exclusive marker creation, durable creation and removal. Abort on any error or ambiguous device response. Zero PIN buffers.

**Tests:** `TestNoVerifyWhenLocked` observes no connection. `TestNoVerifyBadPinValue` covers missing, short, long and letter PIN values with no card access. `TestWrongPinKeepsLock` observes one attempt. `TestRemovedAfterLockKeepsLock` checks marker after removal. `TestLockWrittenBeforeVerify` covers fsync failure. `TestOutputHasNoSecrets` scans stdout and stderr. `TestBadInput` covers extra line, illegal origin, nonce, unsupported version and invalid PIN.

**Accept:** `GOPROXY=off CGO_ENABLED=1 go test -race -count=1 ./cmd/tara-cardsign && GOPROXY=off CGO_ENABLED=0 go build -o /dev/null ./cmd/tara-brokerd && sh scripts/check-imports.sh`

**Do not** run go get, connect a real reader or remove an ambiguous lock.

## E17-T2b. Implement the IDEMIA profile

**Goal** — Prove one successful authentication-key signature from a scripted IDEMIA card.

**Files:** `cmd/tara-cardsign/card.go`, `cmd/tara-cardsign/card_test.go`, `cmd/tara-cardsign/idemia.go`, `cmd/tara-cardsign/idemia_test.go`, `cmd/tara-cardsign/NOTICE`.

**Do**

1. Port only the pinned IDEMIA profile steps above, citing exact lines and retaining the MIT notice. Require matching ATR, application, PIN1 reference and certificate. Keep one connection and transaction.
2. Normalize DER or profile-specific signature to fixed width and verify locally before removing marker. Exercise the T2a failure suite on this profile.

**Tests:** `TestSignHappyIDEMIA` verifies proof, one VERIFY and removed lock. `TestNoVerifyWhenTriesTwo` asserts zero VERIFY. `TestNoVerifyWhenCounterUnreadable` rejects malformed status. `TestDERtoRS` checks leading-zero limbs and invalid bounds. `TestBadSignatureKeepsLock` refuses output.

**Accept:** `GOPROXY=off CGO_ENABLED=1 go test -race -count=1 ./cmd/tara-cardsign && sh scripts/check-imports.sh`

**Do not** probe other PIN references or reconnect between counter and signing.

## E17-T2c. Implement the Estonian Thales profile

**Goal** — Apply the identical retry and lock guarantees to Thales.

**Files:** `cmd/tara-cardsign/card.go`, `cmd/tara-cardsign/card_test.go`, `cmd/tara-cardsign/thales.go`, `cmd/tara-cardsign/thales_test.go`, `cmd/tara-cardsign/NOTICE`.

**Do**

1. Implement only the identified EstEID Thales authentication sequence with the profile-specific PIN1 reference. Cite sources. Reject unknown, mixed and unsupported profiles before verification.
2. Run all counter, lock, removal, invalid certificate, bad signature and invalid-PIN cases on both profiles under a common table.

**Tests:** `TestSignHappyThales` verifies one VERIFY, exact proof and cleanup. `TestResetAborts` simulates reset after counter and after lock. `TestUnknownCard` sees no verification. `TestBothProfileGuards` checks 2, unreadable and wrong PIN for each.

**Accept:** `GOPROXY=off CGO_ENABLED=1 go test -race -count=1 ./cmd/tara-cardsign && sh scripts/check-imports.sh`

**Do not** fall back to another profile after an error.

## E17-T3a. Run the helper and manage PIN1

**Goal** — Serialize all card work on the host.

**Files:** `daemon/config.go`, `daemon/config_test.go`, `daemon/card.go`, `daemon/card_test.go`, `daemon/daemon.go`, `daemon/daemon_test.go`, `cmd/tara-brokerd/main.go`, `cmd/tara-brokerd/main_test.go`, `cmd/tara-brokerd/card.go`, `cmd/tara-brokerd/card_test.go`.

**Do**

1. Add -card-helper defaulting beside the executable and -card-services with TARA_BROKERD_CARD_SERVICES comma list. Validate known enabled-capable IDs and protocol 2. Serialize helper across services with cancelable wait, recheck eligibility and run with -lock-file and the PIN in the stdin request for at most 60 seconds or remaining deadline. Strictly bound and validate reply. Suppress stderr. Ambiguous execution suspends globally.
2. `card set-pin` stores nothing and fails with the dashboard instruction; `card status` reads no database and reports helper, lock and services (no PIN file); `card unlock` with explicit default-no confirmation of checked PIN1. Guard file changes against concurrent invocation. Changing PIN never removes a marker; PIN storage happens only in the running daemon after a successful dashboard login.

**Tests:** `TestCardSignerRunsHelper` verifies fake binary arguments and mapping. `TestCardSignerTimeout` stops and suppresses diagnostics. `TestOneCardAcrossServices` serializes and checks canceled wait. `TestCardSetPin` covers the dashboard instruction, exit failure and leaving old files untouched. `TestCardStatus` shows no values and no database read. `TestCardUnlockAsks` rejects default and busy.

**Accept:** `GOPROXY=off go test -race -count=1 ./daemon ./cmd/tara-brokerd && sh scripts/check-imports.sh`

**Do not** use shell interpolation, PATH fallback or accept arbitrary helper output.

## E17-T3b. Remember eligibility separately from session presence

**Goal** — Restrict automatic login to a proven expiration for an enrolled owner.

**Files:** `store/schema.go`, `store/schema_test.go`, `store/store.go`, `store/store_test.go`, `store/sessions.go`, `store/sessions_test.go`, `tara/core.go`, `tara/core_test.go`, `tara/broker.go`, `tara/broker_test.go`, `tara/login.go`, `tara/login_test.go`, `tara/login_finish.go`, `tara/login_finish_test.go`, `tara/expiry.go`, `tara/expiry_test.go`, `tara/recovery.go`, `tara/recovery_test.go`, `tara/svc.go`, `tara/svc_test.go`, `tara/taratest/broker.go`, `tara/taratest/broker_test.go`.

**Do**

1. Apply v8 and §9 state transitions, including the enrollment bit on owner save paths. Enroll on successful opted-in owner login. Record eligible expiration only on authoritative death or known cap. Manual cancellation, changed principal or disable suspends or clears durably. Recovery never infers eligibility from a missing row.
2. Under the admission and publication guards check current enabled service, source, owner pin, helper capability and eligibility. Reject a different principal without modifying previous owner. Owner action wins over an automatic attempt.

**Tests:** `TestDisableReenableNoAutologin` retains no eligibility. `TestRestartPreservesSuspension` covers cancellation and unreadable cookies. `TestAutoWrongPrincipal` blocks publication. `TestAutoOnlyAfterExpiry` excludes estimate exhaustion and transient 500.

**Accept:** `GOPROXY=off go test -race -count=1 ./store ./tara/... && sh scripts/check-imports.sh`

**Do not** use not_connected alone or enroll from an agent login. The assistant `login_with_card` tool also never enrols and only uses an existing enrolled or eligible owner; automatic reconnect keeps its stricter eligible-only rule.

## E17-T3c. Scan for eligible expirations

**Goal** — Recover eligible services with bounded backoff and visible stops.

**Files:** `daemon/card_loop.go`, `daemon/card_loop_test.go`, `daemon/daemon.go`, `daemon/daemon_test.go`, `daemon/card.go`, `daemon/card_test.go`, `dashboard/services.go`, `dashboard/services_test.go`, `dashboard/login_flow.go`, `dashboard/login_flow_test.go`, `dashboard/templates/services.html`, `dashboard/templates/service_login.html`.

**Do**

1. Scan on injected clock every minute, stagger services and allow one active card operation. Skip disabled, recovering, suspended, fresh, busy or locked cases. Transient errors back off 5, 10, 20, 40, 60 min capped. wrong_pin, locked_by_us, pin_tries_low, pin_file, pin_missing, pin_unreadable, unsupported_card and ambiguous proof stop until owner action. Preserve stop across restart.
2. Audit each attempt as admin, agent card, fixed outcome. Log only service and stable reason. Show Logs in by ID card, eligibility, owner-only manual method and warning with unlock or dashboard PIN instructions. Cancel and join on shutdown.

**Tests:** `TestCardLoopStartsLogin` runs once for eligible expiry. `TestCardLoopSkipsWhenLocked` covers all services. `TestCardLoopStopsOnWrongPin` survives restart. `TestCardLoopBacksOffOnUpstream` checks exact next times. `TestCardLoopNotForOtherServices` covers opt-out and 500. `TestOwnerWinsRace` checks cancellation and late proof. `TestCardWarning` checks both dashboard texts.

**Accept:** `GOPROXY=off go test -race -count=1 ./daemon ./dashboard && sh scripts/check-imports.sh`

**Do not** retry a nonce or allow an agent to start signing.

## E17-T3d. Package a versioned Linux helper

**Goal** — Ship the helper without changing the existing daemon updater.

**Files:** `.github/workflows/build.yml`, `.github/workflows/release.yml`, `README.md`, `update/update_test.go`, `daemon/card_test.go`.

**Do**

1. Build Linux amd64 on ubuntu-latest and arm64 on ubuntu-24.04-arm with libpcsclite-dev and CGO_ENABLED=1. Add helper and NOTICE to signed Linux archives, retain cgo-free daemon. Keep macOS daemon only.
2. Document pcsclite, ccid, pcscd.socket or Debian pcscd, dashboard PIN entry and delete/replace, service opt-in, physical custody, encryption limits and recovery. E15 replaces only the daemon. Document separate signed helper installation and compatibility checks.

**Tests:** `TestArchiveWithHelper` verifies daemon-only extraction and existing signature checks. `TestHelperProtocolMismatch` disables absent or incompatible helper without breaking other methods. `TestHelperPackagedForLinux` checks workflow matrix and release contents.

**Accept:** `GOPROXY=off go test -race -count=1 ./... && sh scripts/check-imports.sh`

**Do not** download a release or change the E15 updater in this commit.

## E17-T4. Rehearse on authorized hardware (SENIOR with owner)

**Goal** — Confirm the supported card profile and eligibility rules.

**Files:** `docs/tara-login.md`.

**Do**

1. With owner authorization check reader presence without PIN using pcsc_scan -r and pkcs11-tool -L, configure PIN1 privately and run one owner-initiated login.
2. Observe an authorized expiry and one automatic recovery. Record profile, issuer support, timing and suspension behavior only.

**Tests:** Verify one signing operation, matching principal, lock cleanup after success and no automatic attempt while suspended.

**Accept:** SENIOR signs off the redacted rehearsal record and the Linux matrix.

**Do not** test wrong PINs, include secrets or send a medical message.


## Additions (senior, 2026-12-17): offline profile references for T2b–T2c

- The reviewed offline copy of `web-eid/libelectronic-id` at commit `97cb1344101ddb3d2f40752f200bde3e48e2486c` (MIT) is at `/root/.cache/tara-broker-plan/refs/libelectronic-id-97cb134/`, outside the repository. It holds the full `src/electronic-id.cpp` (ATR table), `src/electronic-ids/pcsc/` (`EIDThales.*`, `EstEIDThales.hpp`, `EIDIDEMIA.*`, `EstEIDIDEMIA.hpp`, `PcscElectronicID.hpp`, `pcsc-common.hpp` with `selectFile`, `readFile`, `verifyPin`, `selectSecurityEnv`), `src/electronic-ids/TLV.hpp`, `common.*`, and `lib/libpcsc-cpp` (`CommandApdu`, `SmartCard.cpp`, `transmit` and GET RESPONSE handling). Read it; do not copy it into the repository. Cite `file:line` from that copy next to each ported constant and APDU. Anything the copy does not settle is still a question, not a guess.
- Senior scope amendment 2026-12-17 (E17-T2c): add `cmd/tara-cardsign/main.go` to E17-T2c's files, only to report the PC/SC active protocol (T0/T1) of the connected card to the profile code.

## Additions (senior, 2026-12-19): schema version shift

- v7 is taken by the dashboard services list (`services.favorite`, released in v0.3.8). E17-T3b applies its reconnect-eligibility columns as v8; every "v7" in this epic means v8. The two schema-version assertions in `store/contacts_test.go` move from 7 to 8.

## Additions (senior, 2026-12-19): E17-T1a answers

- **Offer visibility (option a).** Add `tara/svc.go` and `tara/core.go` to E17-T1a's files, only for the card-offer eligibility filter (tested adapter, enabled service, configured `CardServices` entry, `Options.Card` set) and the `Options.Card`/`CardServices` plumbing into the offer snapshot. `Options` stays in `tara/broker.go`.
- **Wire validation (option b).** `authn` gets only the JSON tags on `WebEIDToken`; no new exported `authn` names and no contracts change. The token checks (ES384, `web-eid:1.0`, standard Base64, 96-byte signature, bounded appVersion) and the digest live unexported in `providers/govsso/card.go`. `TestIDCardDigest` tests that govsso digest against a fixed vector; the fake portal keeps its own verifier and imports no module package.
- **nativeAppVersion.** The fixed literal `tara-cardsign 1` stays as the value sent to TARA. No build-info lookup.
- **Eligibility (option a).** T1a admits `Owner` card attempts only; `AutomaticCard` stays refused in `BeginLogin` until E17-T3b adds durable eligibility. The runtime may already accept the source so T3b only opens the gate.
- **Scope amendment (E17-T1a rework).** Add `daemon/identity_test.go` and `services/eesti/portal_test.go`, `services/fines/portal_test.go`, `services/health/portal_test.go` to E17-T1a's files for the manifest and wrapper fixtures that assert the newly declared GovSSO card capability.

## Additions (senior, 2026-12-19): E17-T2b rework scope

- **Scope amendment (E17-T2b rework).** Add `cmd/tara-cardsign/thales_test.go` to E17-T2b's files, only for the corrected `idemiaTestCertSteps` fixture after the pinned IDEMIA certificate read now requires the select FCI.

## Additions (review, 2026-12-19): E17-T3a platform files

- E17-T3a may add `daemon/card_platform_unix.go`,
  `daemon/card_platform_other.go`, `cmd/tara-brokerd/card_platform_unix.go`
  and `cmd/tara-brokerd/card_platform_other.go` for the build-constrained shared
  card guard and helper process operations, with unsupported-platform
  implementations.

## Additions (senior, 2026-12-19): schema-version assertions (E17-T3b)

- Option 2, as a standing rule: any task that applies a new schema version may update the plain `schema_version` equality assertions in any `store/*_test.go` file (today `store/contacts_test.go` and `store/service_list_test.go`) to the new number without asking. Nothing else in those files changes.

## Additions (senior, 2026-12-19): E17-T3b scope amendment

- **Scope amendment (E17-T3b rework).** Add `tara/identity.go` to E17-T3b's files, only for the one-line `quarantineSelf` expiry cause so an identity mismatch quarantines with its own cause and suspends card reconnect instead of making it eligible.

## Additions (senior, 2026-12-20): E17-T3c scope for the atomic stop

- The review found that an unconditional `SetCardState` after a failed automatic attempt can delete a newer owner session. Owner action must win (`TestOwnerWinsRace`), so add `store/sessions.go`, `store/sessions_test.go`, `tara/card.go`, `tara/card_test.go`, `tara/login.go`, `tara/login_test.go`, `tara/broker.go` and `tara/broker_test.go` to E17-T3c's files, only for a guarded suspension: apply the stop atomically for the exact automatic attempt and the pinned owner, and leave the state alone when a newer owner login or session exists. No other behaviour change in those files.

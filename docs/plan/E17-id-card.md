# E17. Login with an ID card in a reader on the daemon's host

**Executor: CODER** for T1–T3, **SENIOR with the owner** for T4 (real card and reader). Goes after E16.

Research: `/root/.cache/tara-broker-plan/RESEARCH-id-card.md` (TARA-Login v1.12.1 sources, Web eID, OpenSC, libelectronic-id). The senior copies the parts a task needs into the task; the coder does not need the research file.

## Decisions (SENIOR, owner 2026-12-15)

- **Why.** GovSSO ends every portal session 12 hours after the TARA login. The owner wants agents to run for months. The owner's ID card (or residence permit card) stays in a USB reader on the daemon's host; **PIN1 is stored for the daemon** (owner: "вставил и забыл"). The daemon logs in again by itself whenever a session ends.
- **PIN2 is never stored, asked for or used.** Only the authentication key (PIN1) is touched.
- **The card is never locked by us.** PIN1 is sent only when a fresh read of its retry counter on the card says **3 of 3**; at most one verification per attempt; before it, a lock file is written; after a wrong PIN, a card removed mid-way, a crash or any unclear result, the lock stays and no automatic attempt is made until the owner clears it. A wrong stored PIN then still leaves the card with 2 tries.
- **Card work lives in a separate helper binary**, `tara-cardsign`, Linux only, built with cgo against pcsc-lite. The daemon stays `CGO_ENABLED=0`. The helper does exactly one thing: given an origin and a nonce, return the authentication certificate and the Web eID signature. No other signing operation exists.
- **PC/SC directly, not PKCS#11.** OpenSC 0.27.1 can report clear PIN flags when reading the counter failed, so the helper talks to the card itself (exclusive PC/SC connection and transaction), with the APDUs of RIA's libelectronic-id for the two current card profiles (IDEMIA, Thales).
- **PIN1 at rest:** `<StateDir>/card.pin`, mode 0600, digits only (owner's choice: stored in the app). Never in the database, logs, audit, dashboard, environment, flags or errors.
- **Only where a reader can be plugged in.** Agents and daemons usually run on headless VPS without USB (owner, 2026-12-15); there the card is not available and E16-T3 (the agent shows the QR) is the way. The card is for a daemon on a machine at home or in the office.
- **Which services log in by card** is the owner's choice: `-card-services health,eesti` (env `TARA_BROKERD_CARD_SERVICES`). Others keep Smart-ID and Mobile-ID only.

### The TARA exchange (from TARA-Login v1.12.1)

1. The service's normal login start, redirects through GovSSO to `GET https://tara.ria.ee/auth/init?login_challenge=…` (200). The page must contain `form#idCardForm`; otherwise the card is not offered: stop before touching the card. Take the `_csrf` value from the page.
2. `POST /auth/id/init`, empty body, headers `Accept: application/json`, `X-CSRF-TOKEN: <csrf>`, `Origin: https://tara.ria.ee`, `Referer: <the auth/init URL>` → 200 `{"nonce":"…"}` (44–128 characters). The nonce lives 5 minutes and is single use.
3. The proof (Web eID `web-eid:1.0`, ES384): `digest = SHA-384( SHA-384("https://tara.ria.ee") || SHA-384(nonce as sent, UTF-8) )`, signed with the authentication key (EC P-384); the signature is `r || s`, each left-padded to 48 bytes (96 bytes).
4. `POST /auth/id/login`, `Content-Type: application/json`, same headers, body:
   `{"authToken":{"unverifiedCertificate":"<base64 DER>","algorithm":"ES384","signature":"<base64 96 bytes>","format":"web-eid:1.0","appVersion":"https://github.com/EmpiresHQ/tara-broker"},"extensionVersion":"none","nativeAppVersion":"tara-cardsign <version>","statusDurationMs":"0"}`
   → 200 `{"status":"COMPLETED"}`. 400 (bad state, nonce or proof), 403 (session or CSRF), 500 (server, OCSP) are failures of the attempt.
5. `POST /auth/accept` with the form body `_csrf=<csrf>` and on through the redirects: this is the existing `finishLogin`.

---

## E17-T1. The ID-card login in the core, against a fake signer

**Files:** `tara/broker.go` (the method constant), `tara/login.go` (dispatch), `tara/login_id.go` (new), `tara/login_id_test.go` (new), `tara/options.go` or wherever `Options` lives (the signer), `testutil/fakeportal/` (the two endpoints and the form), `docs/plan/contracts.md` is NOT yours (the senior adds the names below).

**Do**

1. `LoginIDCard LoginMethod = "id-card"`. `type CardSigner interface { Sign(ctx context.Context, origin, nonce string) (cert, sig []byte, err error) }` in `tara`, and `Options.Card CardSigner` (nil: the method is refused with `CodeBadRequest` "no ID card is set up").
2. `tara/login_id.go`, mirroring `login_mid.go`: steps 1–5 above with the attempt's jar, timeouts and cancellation. The origin is the TARA base URL's scheme and host exactly (`https://tara.ria.ee` by default), never taken from a redirect. One `Sign` call per attempt at most, never retried in the attempt; the attempt moves to `verifying` before `Sign`. Responses at most 64 KiB; anything other than the expected status and JSON fails the attempt with a sentence of ours. Then `finishLogin`.
3. `fakeportal`: the TARA page gets `form#idCardForm` (switchable off), `POST /auth/id/init` issues a nonce bound to the session, `POST /auth/id/login` verifies the proof with the certificate's public key and the exact digest of step 3, consumes the nonce, and answers like TARA.
4. The signer's error is passed on as the attempt's error text only when it is one of the helper's codes (T2); never any other text.

**Tests:** `TestIDCardLogin` (fake signer with a P-384 key made in the test; the session is connected), `TestIDCardDigest` (a fixed key, origin and nonce → the exact digest; a nonce with `=` padding is hashed as sent), `TestIDCardNoFormNoSign` (form missing → zero `Sign` calls), `TestIDCardSignOnce` (TARA answers 400 → one `Sign` call, attempt failed), `TestIDCardHeaders` (CSRF, Origin, Referer, content types), `TestIDCardNoSigner`, `TestIDCardCancelBeforeSign` (zero calls).

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./testutil/...` and `sh scripts/check-imports.sh`

## E17-T2. `tara-cardsign`, the card helper

**Files:** `cmd/tara-cardsign/` (new: `main.go`, `card.go`, `idemia.go`, `thales.go`, `lock.go`, tests), `go.mod`/`go.sum` (`github.com/ebfe/scard v0.0.0-20241214075232-7af069cabc25`, BSD licence, already in the module cache: `go get` works with `GOPROXY=off GOFLAGS=-mod=mod`), `scripts/check-imports.sh` (a row for `cmd/tara-cardsign`: nothing of this module), `docs/plan/contracts.md` is NOT yours.

**Do**

1. Build tags `linux && cgo`; a stub for other builds that prints `the ID card helper runs on Linux only` and exits 2. Not built by the existing release job (T3 adds it).
2. Interface: `tara-cardsign -pin-file FILE -lock-file FILE`. Reads one JSON line on stdin `{"origin":"…","nonce":"…"}`; writes one JSON line on stdout: `{"certificate":"<base64 DER>","signature":"<base64 96 bytes>"}` or `{"error":"<code>"}`, exit 0 or 1. Codes: `no_reader`, `no_card`, `card_busy`, `unsupported_card`, `locked_by_us` (lock file present), `pin_tries_low` (counter not exactly 3, or unreadable), `pin_file` (missing, not 0600, not 4–12 digits), `wrong_pin`, `card_removed`, `bad_request`, `internal`. Nothing else ever reaches stdout or stderr: no APDU, no PIN, no certificate subject.
3. Order, all inside one exclusive connection (`SCARD_SHARE_EXCLUSIVE`) and one transaction (`BeginTransaction`/`EndTransaction`): check the lock file (present → `locked_by_us`, no card access at all); validate input (origin `https://…` without path; nonce 44–128 characters); connect, detect the profile by ATR and application select (IDEMIA, Thales; else `unsupported_card`); read the authentication certificate; read the PIN1 retry counter (must succeed and be 3); read and check the PIN file; **write the lock file and fsync it and its directory**; VERIFY PIN1 once; compute the digest of E17's step 3; sign with the authentication key; convert to `r || s` 96 bytes and verify it locally with the certificate's public key; **only then remove the lock file**; output. Any card error after the lock file was written leaves it. PIN bytes are zeroed after use.
4. APDUs: port the sequences of RIA's libelectronic-id at commit `97cb1344101ddb3d2f40752f200bde3e48e2486c` (`src/electronic-ids/pcsc/EIDIDEMIA.cpp`, `EIDThales.cpp`, `PcscElectronicID.hpp`): application select, authentication certificate file, PIN retry counter, VERIFY, security environment and signature for the authentication key. Put the source file and line of each APDU in a comment next to it (MIT licence: keep its copyright notice in `cmd/tara-cardsign/NOTICE`).
5. The card is reached through a small interface (`transmit([]byte) ([]byte, error)` plus connect, transaction and ATR) so tests run against a scripted fake card.

**Tests:** with a fake card for each profile: `TestSignHappyIDEMIA`, `TestSignHappyThales` (exactly one VERIFY; the signature verifies; lock file gone), `TestNoVerifyWhenTriesTwo`, `TestNoVerifyWhenCounterUnreadable`, `TestNoVerifyWhenLocked` (no card access at all), `TestNoVerifyBadPinFile` (missing, 0644, letters), `TestWrongPinKeepsLock` (one VERIFY, lock stays, `wrong_pin`), `TestRemovedAfterLockKeepsLock`, `TestLockWrittenBeforeVerify` (the fake card checks the file exists when VERIFY arrives), `TestOutputHasNoSecrets` (PIN digits and the card's subject never in stdout/stderr), `TestDERtoRS` (leading zero limbs), `TestBadInput`.

**Accept:** `GOPROXY=off CGO_ENABLED=1 go test -race -count=1 ./cmd/tara-cardsign/` (the coder's box has pcsc-lite) and `sh scripts/check-imports.sh`

## E17-T3. The daemon logs in by card; commands; the release builds the helper

**Files:** `daemon/config.go`, `daemon/daemon.go`, `daemon/card.go` (new), `daemon/card_test.go` (new), `cmd/tara-brokerd/main.go`, `cmd/tara-brokerd/card.go` (new), `cmd/tara-brokerd/card_test.go` (new), `dashboard/login_flow.go`, `dashboard/templates/service_login.html`, `dashboard/templates/services.html`, their tests, `.github/workflows/release.yml`, `.github/workflows/build.yml`, `README.md`.

**Do**

1. `Config.CardHelper` (flag `-card-helper`, default `tara-cardsign` next to the daemon's own executable) and `Config.CardServices []string` (flag `-card-services`, env `TARA_BROKERD_CARD_SERVICES`, comma separated). With both set and the helper present, the daemon gives the core a `CardSigner` that runs the helper per call (`-pin-file <StateDir>/card.pin -lock-file <StateDir>/card.lock`), one at a time (a mutex), 60 s timeout, and maps its code to an error.
2. **Automatic login.** A loop on the daemon's clock, every minute: for each card service that is `not_connected` and enabled and has no attempt in progress, and when `card.lock` does not exist: `BeginLogin(service, LoginIDCard)`. After a failed attempt: helper codes `wrong_pin`, `locked_by_us`, `pin_tries_low`, `pin_file`, `unsupported_card` → no more automatic attempts until the owner acts (`card.lock` or a fixed problem); every other failure → try again after 5 min, doubling to at most 1 hour. Every automatic attempt is audited (`Kind "admin"`, agent `card`, tool the login tool, the outcome). Log at `Info` `card login` with service and outcome; at `Warn` when automatic attempts stop, with the code.
3. `tara-brokerd card set-pin` (reads PIN1 twice without echo from the terminal, or once from a pipe; 4–12 digits; writes `card.pin` 0600 atomically), `tara-brokerd card status` (helper found, pin file present and 0600, lock present, the card services), `tara-brokerd card unlock` (asks `Was the card's PIN1 checked and is the stored one right? [y/N]`, then removes `card.lock`). None prints the PIN.
4. Dashboard: the login page offers "ID card" when the signer exists; the services page shows, for card services, `Logs in by ID card` and, when automatic attempts stopped, the reason in the `.warning` style with `tara-brokerd card unlock` / `card set-pin`.
5. `release.yml` and `build.yml`: build `tara-cardsign` for linux/amd64 on `ubuntu-latest` and linux/arm64 on `ubuntu-24.04-arm` with `CGO_ENABLED=1` and `libpcsclite-dev`; put it into the Linux archives next to `tara-brokerd` (the sums and the signature cover them as before). README: the packages (`pcsclite ccid` and `pcscd.socket` enabled; on Debian `pcscd`), `card set-pin`, `-card-services`, and that the card stays in the reader.

**Tests:** `TestCardLoopStartsLogin` (a disconnected card service gets one attempt), `TestCardLoopSkipsWhenLocked`, `TestCardLoopStopsOnWrongPin`, `TestCardLoopBacksOffOnUpstream` (5, 10 min …), `TestCardLoopNotForOtherServices`, `TestCardSignerRunsHelper` (a fake helper script: input line, output mapped), `TestCardSignerTimeout`, `TestCardSetPin` (0600, digits only, mismatch refused), `TestCardUnlockAsks`, `TestCardStatus`, the dashboard tests for the two texts.

**Accept:** `GOPROXY=off go test -race -count=1 ./...` and `sh scripts/check-imports.sh`

## E17-T4. On the real card (SENIOR with the owner)

Install `ccid opensc pcsc-tools`, enable `pcscd.socket`, check the reader and card without PIN (`pcsc_scan -r`, `pkcs11-tool -L`), `card set-pin`, one manual login from the dashboard by card, then the automatic one after a forced session end. Record in `docs/tara-login.md`: the card profile, what TARA accepted, timings.

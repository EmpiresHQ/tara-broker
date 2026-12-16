# HF1. Health: a refused part does not sink a multi-call tool

Bugfix found live on 2026-12-16. Runs after E18, before E19.

Evidence. As a represented child, the token's `whoami`, `appointments`, `referrals`,
`prescriptions` and `history` all work, so switching is fine. `profile` failed whole
with `resource_denied`. `profile` makes three calls (`practitioner`,
`contact-details`, `ehic`). One of them gets 401 or 403 for a child. At that point the
error is still `tara.ErrMaybeExpired`. `collectResults` (`services/health/tools.go`)
tolerates only `tara.CodeResourceDenied`, so it returns the raw error. The core turns it
into `resource_denied` only after the handler returns (`tara/expiry.go` `shapeExpiry`),
so the whole tool is refused and the child's family doctor is lost with it. The daemon
log said only `operation failed service=health code=resource_denied`, with no step
and no status.

## HF1-T1. Classify a refusal inside the handler, keep the other parts

**Goal** — A multi-call health tool returns every part the portal gave and marks only
the refused part. A dead session still fails the whole call as `not_connected`.

**Files:** `services/health/tools_overview.go`, `services/health/tools_overview_test.go`, `tara/expiry.go`, `tara/svc.go` (or the file that defines `Op`),
`tara/expiry_test.go`, `services/health/tools.go`, `services/health/tools_basic.go`,
`services/health/tools_profile.go`, `services/health/tools_test.go`,
`services/health/tools_profile_test.go`, `services/health/testdata/expected/*` (profile and overview
only), `docs/plan/E4-projections.md`, `docs/plan/contracts.md` (one line for the new `Op` method).

**Do**

1. Add `func (op *Op) Refusal(ctx context.Context, err error) error` to the core. It runs
   the same decision as `shapeExpiry` for an error a plugin got in the middle of its
   handler:
   - not a maybe-expired or expired error → return `err` unchanged;
   - session confirmed dead → `CodeNotConnected`;
   - the check itself failed → the check's error;
   - otherwise → `CodeResourceDenied`.

   Confirm expiry at most once per operation; a second call reuses the first answer.
   No new network traffic beyond that one check.
2. `collectResults` and the two hand-written tolerant spots in `tools_basic.go` call
   `op.Refusal` on a call's error, then keep tolerating `CodeResourceDenied` per part as
   today (`{"error":"resource_denied"}` under that part's key). Any other code still
   fails the tool.
3. `profile`: add `organizationRegCode`, `practitionerCode` and `practitionerListName`
   to the practitioner projection (`practitionerPaths`). They are in the portal answer
   already (`testdata/practitioner.json`). Update the profile output schema and the
   expected fixture.
4. `overview`: its practitioner projection (`overviewPractitionerPaths`) keeps the same
   practice fields as `profile`: `organizationName`, `organizationRegCode`,
   `practitionerName`, `practitionerCode`, `practitionerListName`, `platform.name`,
   `platform.code` (when present) and `platform.url`. Live, 2026-12-16: `overview` works
   for every represented child but drops `platform`, so the children's patient platform
   is not visible today. Update the overview output schema, the expected fixture and
   `docs/plan/E4-projections.md`, which lists the projected fields. This is the source
   of the E19 care registry.
5. The core's refusal log line carries the endpoint name and the HTTP status. Example:
   `operation failed service=health code=resource_denied endpoint=ehic status=403`.
   Never the query, the body, an actor id or a personal code.

**Tests:**
- `TestRefusalDeadSessionNotConnected`: a 401 part with a failed liveness check gives
  `not_connected` for the whole tool.
- `TestRefusalLiveSessionPartDenied`: profile as a child, where the fake portal refuses
  `ehic` with 403, returns practitioner and contact details plus
  `ehic: {"error":"resource_denied"}`.
- `TestRefusalCheckedOnce`: two refused parts make one liveness call.
- `TestProfileHasPracticeCodes`.
- `TestOverviewHasPlatform`: overview as a child keeps the platform and the practice
  codes.
- `TestRefusalLogHasStepAndStatus`: no ids in the line.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./services/health/...`

**Do not:**
- change the switch logic or `Current`;
- add retries;
- log personal data.

## Additions (owner answers to the CODER's questions, 2026-12-16)

These override the task text above.

1. **Files.** Also allowed: `tara/types.go` (defines `Op`), `tara/execute.go` (builds `Op` and logs the failure) and `tara/client.go`. Attach what `Op.Refusal` needs (core, svc, operation generation) to `Op` when `handle` builds it, in an unexported field. No global state.
2. **Log line.** Option (a): the client records the last refused request's endpoint name and HTTP status. `Op.Refusal` and the execute log line report them as `endpoint=<name> status=<code>`. `services/health/service.go` stays unchanged. `tara.Error` gets no new fields.
3. **Projections.**
   - `profile`: its current paths plus `organizationRegCode`, `practitionerCode`, `practitionerListName` and `platform.code`. Update `TestProfileNotTheAnswer` accordingly.
   - `overview`: keeps `insured` and `insuredUntil` plus the eight listed practice fields.
4. **Tests through the real core.** Run them with `Core.Run` and `testutil/fakeportal`, as the listed names say.

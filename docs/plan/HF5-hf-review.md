# HF5. Follow-ups from the Fable review of HF1-HF3

**Executor: CODER.** One task, one commit, under the plan README rules. Source: `/root/.cache/tara-broker-plan/reviews/ponytail-hf-580bb8d.md`, findings 1-3. No live traffic.

## HF5-T1. Cover appointments, quiet discovery, nullable practitioner fields

**Files:**
- `services/health/tools_basic_test.go` (or a new `services/health/appointments_refusal_test.go`)
- `tara/expiry.go`, `tara/core_test.go`
- `services/health/tools_profile.go`, `tools_profile_test.go`, `tools_overview.go`, `tools_overview_test.go`
- `docs/plan/E4-projections.md`

**Do:**
1. Add `TestAppointmentsKeepsOtherPart` through `newIntegrationCore`, with two rows: each of the two endpoints answers 403 in turn. The other part is still returned, and the refused one is `{"error":"resource_denied"}`. The test must fail if either `op.Refusal` call is removed.
2. In `tara/expiry.go` `logLocked`, return without logging when `r.cl == nil` (discovery has no client). Add `TestDiscoveryRefusalLogsNothing`: a 403 on the identity list writes no "operation failed" line.
3. In the `profile` and `overview` output schemas, the practitioner fields that can be `null` in a portal answer (`insuredUntil`, `platform`, and every practitioner string) accept `null`, e.g. `"type":["string","null"]`. Update the schema tests and `E4-projections.md`.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/... ./services/health/...`

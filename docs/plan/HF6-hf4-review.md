# HF6. Follow-ups from the Fable review of HF4 and HF5

**Executor: CODER.** One commit per task, under the plan README rules. Source: `/root/.cache/tara-broker-plan/reviews/ponytail-hf4-f4691d5.md`, findings 1, 2, 4 and 5. Runs on master after HF4-T6 and before E19. No live traffic. Finding 3 (shared failure logging) is not scheduled.

## HF6-T1. Test the "same person" checks and the empty tool list

**Files:**
- `dashboard/*_test.go` (a new `dashboard/principal_change_test.go` is fine)
- `store/tokens_test.go`
- `tara/taratest/` only if the fake broker needs a hook to change the principal after `Statuses()` returns

**Do:**
1. Add one test with a fake broker whose `Statuses()` switches the principal right after it returns (before the identity reads). Open `/`, `/tokens` and `/api/grants`. None of them may show the new principal's identities, and `/tokens` must not offer them as a grant. The test must fail if any one of the three checks (`dashboard/services.go:340`, `dashboard/api.go:424`, `dashboard/tokens.go:460`, line numbers at f4691d5) is removed.
2. Next to `TestGrantsOfUnlimitedIgnoresToolRows`, add a test: create a limited grant, delete its `grant_tools` rows directly in SQL, read it back. `Tools` is non-nil and empty. The test must fail if the `limited != 0` check is replaced by `false`.

No production code changes.

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard/... ./store/...`

## HF6-T2. Nullable contacts and insured in the health schemas

**Files:** `services/health/tools_profile.go`, `tools_profile_test.go`, `tools_overview.go`, `tools_overview_test.go`, `docs/plan/E4-projections.md`

**Do:** In the output schemas, `contacts` becomes `"type":["array","null"]` and `insured` becomes `"type":["boolean","null"]`. Put `error` back to `"type":"string"` (the tool never sends `null` there). Update the schema tests and `E4-projections.md`. Tool answers do not change.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/...`

## HF6-T3. Remove the HF4-T1 leftovers

**Files:** `daemon/control.go`, `daemon/daemon.go`, `cmd/tara-brokerd/login.go`, `cmd/tara-brokerd/login_test.go`

**Do:**
1. Replace the two calls of `controlSocketPath` in `daemon/daemon.go` with `ControlSocketPath` and delete the wrapper in `daemon/control.go`.
2. Delete the unused `AttemptID` and `Method` fields of `loginEvent` and `TestLoginUnreadableEventFields`.

Behaviour, output and error texts do not change.

**Accept:** `GOPROXY=off go vet ./... && go test -race -count=1 ./daemon/... ./cmd/...`

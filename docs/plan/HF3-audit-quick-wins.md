# HF3. Quick wins from the ponytail audit

**Executor: CODER.** Three tasks, one branch and one commit each, under the plan README rules. Source: `/root/.cache/tara-broker-plan/reviews/audit-2026-12-16-568e176.md`, findings 15, 13, 14. These are behaviour-preserving changes: every existing test keeps passing unchanged unless a step below says otherwise. No live traffic.

## HF3-T1. List paging without quadratic re-encoding

**Files:** `services/health/tools.go`, `services/health/tools_test.go`.

**Do:**
1. `listResult` first encodes the full remaining list. If it fits, return it.
2. Otherwise find the largest prefix that fits with `sort.Search` over the prefix length. The encoded size grows with every added item, so the search is valid.
3. The answer must be byte-identical to today's for every input, including the cut point, `next_offset`/total fields and the single-item-too-large error.

**Tests:**
- `TestListResultMatchesLinearScan`: a deterministic pseudo-random table of at least 500 lists of varied item sizes and limits. Compare the new function with a copy of the old linear algorithm kept in the test file.
- Existing `TestListResultPaging`, `TestListResultBadOffset`, `TestListResultSingleItemTooLarge`, `TestPrescriptionsWindow`, `TestHistoryWindow` and `TestServicesPaging` pass unchanged.

**Accept:** `GOPROXY=off go test -race -count=1 ./services/health/...`

## HF3-T2. Schema upgrades as a list

**Files:** `store/store.go`, `store/store_test.go`.

**Do:**
1. Replace the per-version upgrade functions and the switch with a loop over an ordered slice of schema steps (v1→v2, v2→v3).
2. Keep one transaction per step, exactly as now, the same error wrapping, and the refusal of a newer schema.
3. A new version must cost one slice entry only.

**Tests:**
- Existing `TestMigrateV1ToV2`, `TestMigrateV2ToV3`, `TestOpenNewDatabaseIsV3`, `TestOpenRefusesNewerSchema` and `TestOpenClosesHandlesOnMigrationFailure` pass unchanged.
- Add `TestMigrateV1ToV3InOneOpen`.

**Accept:** `GOPROXY=off go test -race -count=1 ./store/...`

## HF3-T3. One place to forget a session's leftovers

**Files:** `tara/core.go`, `tara/expiry.go`, `tara/login_finish.go`, `tara/close.go`, `tara/worker.go`, `tara/core_test.go`.

**Do:**
1. Add `func (s *session) clearWorkLocked()`, which zeroes the retry and "not saved yet" fields that the three places reset today. Call it from those three places.
2. Add `answerAll(waiters, err)` and use it in the four waiter loops. Each channel has room for one value and is answered once, so the send must not block. Keep it that way.
3. Change nothing else.

**Tests:**
- Add `TestClearWorkResetsEveryField`. It sets every field to non-zero and checks each is zero after the call; a reflection walk over the named fields is fine in this test.
- All of `./tara` passes with `-race`.

**Accept:** `GOPROXY=off go test -race -count=1 ./tara/...`

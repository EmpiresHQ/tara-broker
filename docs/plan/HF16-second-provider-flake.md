# HF16. A flaky second-provider identity test

**Executor: CODER.** One task, one commit, under the plan README rules. Same class as HF8, HF14 and HF15.

Source: on 2026-12-18 the full gate failed twice, on branches task/E16-T3g and task/E20-T1, neither of which touches `daemon/`:

```
--- FAIL: TestOwnerReuseSecondProvider
    identity_test.go:1041: the second portal login advanced the first portal's source time
```

It passed 5/5 alone and in the next full runs. Step 6 of the test logs in to the second portal and then asserts that the owner's source row for the first portal (`e2eService`) keeps its `LastSeen`. Something wrote the first portal's source in that window.

## HF16-T1. Find what touches the first portal's source during the second login

**Files:** `daemon/identity_test.go`; only if the cause is in production, the file that records identity sources (likely under `tara/` or `store/`) and its test, with the cause stated in the commit message.

**Do:**
1. Find every writer of an identity source's `LastSeen` for a service (actor discovery, refresh, keepalive, the identity recorder). Work out which one can run for the first portal while step 6 advances the fake clock for the second login: for example a background actor refresh or keepalive of the first session that the clock movement makes due.
2. If production writes the first portal's source as a side effect of the second portal's login, that is a real bug: fix it and add a deterministic test.
3. If the first portal's own background work legitimately refreshes its source, fix the test the HF8/HF14 way: quiesce or wait for the first portal's background work before taking the baseline, or take the baseline in a way that excludes the first portal's own refresh. Keep the assertion's intent: the second portal must not write the first portal's source.

**Tests:** `GOPROXY=off go test -race -count=30 -run 'TestOwnerReuseSecondProvider' ./daemon/` passes; so does `-count=3` of `./daemon/`.

**Accept:** the two commands above and `GOPROXY=off go test -race -count=1 ./...`.

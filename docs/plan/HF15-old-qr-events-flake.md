# HF15. A flaky legacy QR events test

**Executor: CODER.** One task, one commit, under the plan README rules. Same class as HF8 and HF14.

Source: on 2026-12-18 the full gate on branch task/E19-T10e failed once:

```
--- FAIL: TestOldQRClient/old_fields
    control_test.go:1092: the events stream ended before the expected line: EOF
```

It passed 20/20 when rerun alone. Line 1092 waits for the third line (state `done`) after `b.SetLogin(... State: "done" ...)`; the stream ended first.

## HF15-T1. Find why the events stream can end before the done line

**Files:** `daemon/control_test.go`; only if the cause is in production, `daemon/control.go` (or the file that serves `/v1/login/{service}/events`) and its test, with the cause stated in the commit message.

**Do:**
1. Read the events handler and the test helpers (`ctlOpenEvents`, `ctlNextLine`, the fake broker's `SetLogin`). Find the interleaving where the stream closes before writing the `done` line: for example, the handler sees the done state, decides the attempt is finished and ends without flushing the final line, or a poll tick sees two changes at once and only the last one is written.
2. If production can drop the final line, that is a real bug: a CLI client would never see `done`. Fix it so the final state is always written before the stream ends, and add a test that forces the interleaving deterministically (no sleeps).
3. If only the test races the fake clock, fix the test the HF8/HF14 way: wait for a known step before moving the clock.

**Tests:** `GOPROXY=off go test -race -count=50 -run 'TestOldQRClient' ./daemon/` passes; so does `-count=3` of `./daemon/`.

**Accept:** the two commands above and `GOPROXY=off go test -race -count=1 ./...`.

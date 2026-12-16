# HF2. Fixes from the ponytail review of v0.2.0..568e176

**Executor: CODER.** One task, one branch, one commit, under the plan README rules (Red, Green, Refactor; four gates; Accept). Source: `/root/.cache/tara-broker-plan/reviews/ponytail-2026-12-16-568e176.md`, findings 1, 2, 7, 8. No live traffic.

## HF2-T1. Terminal login and control socket fixes

**Files:**
- `cmd/tara-brokerd/login.go`, `cmd/tara-brokerd/login_test.go`;
- `cmd/tara-brokerd/main.go`, `cmd/tara-brokerd/main_test.go` (only for `admin set-password`);
- `daemon/control.go`, `daemon/control_test.go`.

**Do**
1. **State directory from the environment.** `login` and `admin set-password` take the state directory as `run` does: the flag first, then `TARA_BROKERD_STATE_DIR`, then the default. Reuse the existing helper `run` uses (`flagOrEnv` or its equivalent); do not write a new one.
2. **No terminal, no silent QR.** Before the POST: if standard output is not a terminal and neither `-json` nor `-mobile-id` is given, exit non-zero with `the QR code needs a terminal; use ssh -t or -json`. Start nothing on the daemon. Tests that start a QR login with a fake must state that they have a terminal.
3. **Ctrl-C at the Mobile-ID prompt** exits 130 and sends **no** DELETE: this command has started nothing yet.
4. **Finished logins drop the link.** In the control socket's event stream, when the state is `done` or `failed`, clear `DeviceLink` and `ControlCode` before writing the line, matching `docs/control-socket.md` and the dashboard.

**Tests:**
- `TestLoginStateDirFromEnv`;
- `TestSetPasswordStateDirFromEnv`;
- `TestLoginNoTerminalRefuses` (no request reaches the fake socket);
- `TestLoginInterruptWhileAskingMobileID` now expects no DELETE;
- `TestControlEventsStream` asserts a `done` line has no device link and no control code.

**Accept:** `GOPROXY=off go test -race -count=1 ./cmd/... ./daemon/...`

**Do not** remove the live-socket probe or other code the review calls bloat; that is a separate owner decision.

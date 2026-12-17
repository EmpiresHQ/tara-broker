# HF7. A command that prints the dashboard URL

**Executor: CODER.** One task, one commit, under the plan README rules. Owner request 2026-12-17: on macOS Homebrew starts the daemon silently, and the README asks the owner to read `addresses.json` by hand. No live traffic.

## HF7-T1. `tara-brokerd url`

**Files:** `cmd/tara-brokerd/main.go`, a new `cmd/tara-brokerd/url.go` and `url_test.go`, `README.md`

**Do:**
1. Add the subcommand `tara-brokerd url [--state-dir DIR]`. The state directory comes from `flagOrEnv(*stateDir, "TARA_BROKERD_STATE_DIR")`, falling back to `daemon.DefaultStateDir()`, the same way `login` does.
2. Read it with `daemon.ReadAddresses`. If `DashboardAddr` is set, print `http://<dashboard_addr>/` and one newline to stdout, nothing else, and exit 0.
3. If the file is missing or has no dashboard address, print one line to stderr, `the daemon is not running or has not written its addresses yet (<dir>/addresses.json)`, and exit 1. No waiting and no retries.
4. Add the command to the usage text.
5. In `README.md`, replace the `cat ~/.local/state/tara-brokerd/addresses.json` instructions with `tara-brokerd url`. On macOS also show `open "$(tara-brokerd url)"`.

**Tests:** `TestURLPrintsDashboard` (a temp state directory with addresses.json gives the exact stdout line, exit 0). `TestURLNoDaemon` (no file and a file without `dashboard_addr` both give exit 1, the stderr line, and empty stdout). `TestURLStateDirEnv` (the env var is used when the flag is not given).

**Accept:** `GOPROXY=off go test -race -count=1 ./cmd/...`

## Additions

- Owner decision 2026-12-17, overrides HF7-T1 steps 2-3 and its tests: `tara-brokerd url` prints both URLs, from `addresses.json`:
  ```
  dashboard: http://<dashboard_addr>/
  mcp:       http://<mcp_addr>/mcp
  ```
  `tara-brokerd url dashboard` and `tara-brokerd url mcp` print only that one bare URL (for scripts and `open "$(tara-brokerd url dashboard)"`). Any other argument: usage error, exit 2. If an address that is asked for is missing, the same stderr line as step 3 and exit 1; in the two-line form both must be present. Tests: `TestURLPrintsBoth`, `TestURLOne` (dashboard and mcp), `TestURLNoDaemon`, `TestURLStateDirEnv`, `TestURLBadArg`. The README shows `tara-brokerd url` and, on macOS, `open "$(tara-brokerd url dashboard)"`.

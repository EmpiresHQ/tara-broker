# E14. A simpler first install

**Executor: CODER** for T1–T4, **SENIOR** for T5. From issue #1 (the owner's install of v0.1.0 on macOS, 2026-12-15).

**Goal (owner, 2026-12-15): a one-link install.** The owner copies the link of one page on GitHub to their agent; the agent installs and sets up everything. The owner only does what nobody else can: confirm the portal login with Smart-ID, and restart the agent at the end. Every command the agent needs therefore runs without a terminal.

## Decisions (SENIOR, owner 2026-12-15)

- `agents install` asks about **people**, not about pairs of a service and a person. One question per person, `y`/`n`, Enter is yes. A chosen person is granted in every connected service where that person is an identity. Finer choices (one service but not another; tools after E13) are made on the dashboard's token edit page. Every person answered yes is the old "all", children included.
- The dashboard never installs an agent itself (it would write into the agents' files from a web page). It only shows the command to run.
- A busy port is never silently replaced on a later start: agents keep the MCP address. Only the very first start may choose, and then it saves what it chose.
- The agent sets the admin password: it generates one (24 random characters), sets it through a pipe, uses it for `agents install` and shows it to the owner once to keep. The agent runs as the same user and can read the state directory anyway, so the password is no boundary against it.
- **macOS installs through Homebrew, Linux through a download** (owner, 2026-12-15). macOS: a formula in this repository (`Formula/tara-broker.rb`; the repository is its own tap, so no second repository and no extra secret), with a `service do` block, so `brew services start tara-broker` is the LaunchAgent. Linux: `curl` from the latest release and `tara-brokerd service install` (a systemd user unit). Homebrew downloads without the quarantine attribute, so no signing is needed.
- **No Windows install** for now (owner). The release keeps building the Windows archives; the page for agents says Windows is not supported yet.
- Not in this epic: signing and notarizing, a `setup` command.

---

## E14-T1. `agents install`: people, password attempts, the busy port message

**Files:** `cmd/tara-brokerd/agents.go`, `cmd/tara-brokerd/agents_test.go`, `cmd/tara-brokerd/main.go`, `cmd/tara-brokerd/main_test.go`, `README.md` (the install section).

**Do**

1. **People.** Replace the numbered list of `service: name (relation)` and the `Whose data` prompt. Group the identities of every connected service by `actor.ID` (the same person has the same id in every service); keep the order of first appearance; the line of a person is its name and relation from the first service it appears in, then the services: `Mari Maasikas (SELF) — health, fines`. Ask for each person in that order: `Give the agents access to Mari Maasikas (SELF) — health, fines? [Y/n] `. Enter, `y` or `yes` (any case) is yes; `n` or `no` is no; anything else asks the same question again. The grants are every (service, actor) pair of every person answered yes. No person chosen → the command ends with `no person chosen; nothing was created` and exit status 1, nothing created. `-dry-run` prints `would grant <service>: <name> (<relation>)` for every pair as today. A new flag `-everyone` answers yes for every person without asking (for an agent that installs itself); it prints the people it granted.
2. Keep `parseSelection` and the numbered question for the agents (`Agents to connect`) as they are.
3. **Password attempts.** On a terminal: a wrong password (the dashboard's 401) prints `wrong password` and asks again, three attempts in all, then ends as today. A throttled answer ends at once with the existing message, without another attempt. From a pipe: one attempt, as today (another read would eat the answers that follow in the pipe).
4. **Busy port.** In `run`, when `daemon.Run` fails because an address is in use (`errors.Is(err, syscall.EADDRINUSE)`), add one line after the error: `another program uses that port; start with -mcp-addr and -dashboard-addr, and give the dashboard address to "agents install -dashboard"`. Name the same flags in the README's install section.

**Tests:** `TestInstallAsksPerPerson` (two services, the owner in both and a child in one: two questions, the exact lines, the exact grants), `TestInstallPersonEnterIsYes`, `TestInstallPersonNo` (a no leaves that person's pairs out), `TestInstallPersonAskedAgain` (an unknown answer repeats the question), `TestInstallNoPersonChosen` (nothing created, the exact message), `TestInstallEveryoneFlag` (no question asked, every pair granted), `TestInstallWrongPasswordRetries` (terminal: two wrong then right → created; three wrong → ends, three login requests), `TestInstallThrottledNoRetry`, `TestInstallPipedPasswordOneAttempt`, `TestRunBusyPortHint`. Update the existing tests that answer the old `Whose data` question.

**Accept:** `GOPROXY=off go test -race -count=1 ./cmd/... ./agents/...` and `sh scripts/check-imports.sh`

## E14-T2. The addresses are kept in the state directory

**Files:** `daemon/config.go`, `daemon/daemon.go`, `daemon/daemon_test.go` (or a new `daemon/addresses_test.go`), `cmd/tara-brokerd/agents.go`, `cmd/tara-brokerd/agents_test.go`, `README.md`.

**Do**

1. The state directory gets `addresses.json`: `{"mcp_addr":"127.0.0.1:8787","dashboard_addr":"127.0.0.1:8788"}`, mode 0600, written atomically (a temp file in the same directory, then rename) after both listeners are open, whenever its content would change.
2. Which address `run` listens on, for each of the two: the flag if given; else the saved one if the file has it; else, only when the file does not exist (the first start), the default, or when the default is in use the first free port of `default+2, default+4, …` up to 20 tries on the same host (the MCP and the dashboard ports are chosen independently). A saved or flagged address that is in use is an error, as today, with the hint of E14-T1.
3. A file that does not parse or names an address that is not `127.0.0.1:<port>` or `[::1]:<port>` → the start fails with `addresses.json in <dir> is damaged; remove it or start with -mcp-addr and -dashboard-addr`. Nothing is overwritten.
4. `agents install` without `-dashboard` reads `dashboard_addr` from `addresses.json` in the default state directory (`daemon.DefaultStateDir`, or `-state-dir` if the command gets that flag: add it, same meaning as in `run`), and falls back to `http://127.0.0.1:8788` when there is no file. A damaged file → the same error as in 3.

**Tests:** `TestAddressesSavedOnFirstStart`, `TestAddressesReusedOnRestart` (the default is free again but the saved port is used), `TestFirstStartSkipsBusyDefault` (occupy the default: the next free port, saved), `TestSavedAddressBusyFails` (not replaced; the file unchanged), `TestFlagsOverrideSaved` (the flags win and are saved), `TestAddressesDamaged` (bad JSON; a non-loopback address), `TestAddressesFileMode` (0600), `TestInstallReadsSavedDashboard`, `TestInstallDashboardFlagWins`.

**Accept:** `GOPROXY=off go test -race -count=1 ./...` and `sh scripts/check-imports.sh`

## E14-T3. Linux: `tara-brokerd service install`; release files with fixed names; the Homebrew formula

**Files:** `cmd/tara-brokerd/service.go` (new), `cmd/tara-brokerd/service_test.go` (new), `cmd/tara-brokerd/main.go` (the subcommand and the usage), `deploy/tara-brokerd.service` (only if it must move for `go:embed`: an embedded file must be inside the package directory, so copy it to `cmd/tara-brokerd/tara-brokerd.service` and make `deploy/tara-brokerd.service` a note that points there, or the reverse; one source of truth), `scripts/formula.sh` (new), `scripts/formula_test.sh` (new), `.github/workflows/release.yml`, `.github/workflows/build.yml` (runs `scripts/formula_test.sh`), `README.md`.

**Do**

1. `tara-brokerd service install` (Linux only):
   - Copies the running binary (`os.Executable`, symlinks resolved) to `~/.local/bin/tara-brokerd` (mode 0755, through a temp file and rename) unless it already runs from there.
   - Writes the unit of `deploy/tara-brokerd.service` (embedded with `go:embed`, one source of truth) to `~/.config/systemd/user/tara-brokerd.service`, then `systemctl --user daemon-reload` and `systemctl --user enable --now tara-brokerd`.
   - Prints the dashboard address (from `addresses.json` of E14-T2 once the daemon wrote it; wait up to 10 s for the file) and nothing secret.
   - On macOS: `on macOS install with Homebrew: brew services start tara-broker`, exit status 1. Anything else: `service install is not supported on <GOOS> yet`, exit status 1.
2. `tara-brokerd service uninstall` (Linux): `systemctl --user disable --now tara-brokerd`, removes the unit, keeps the binary and the state directory and says so.
3. The commands run through an injected runner (as `agents install` runs agent programs), so tests check the exact `systemctl` arguments and the written files in a temp home without running them.
4. `release.yml`: the archives and the directory inside them lose the tag: `tara-broker-<os>-<arch>.tar.gz` / `.zip`, so `https://github.com/EmpiresHQ/tara-broker/releases/latest/download/tara-broker-linux-<arch>.tar.gz` always names the newest release. The version stays in the binary (`-X main.version`).
5. **Homebrew.** `scripts/formula.sh <tag> <SHA256SUMS file>` prints the formula: class `TaraBroker`, `desc`, `homepage`, `version` (the tag without `v`), `on_macos` with `on_arm` / `on_intel` blocks each with the `url` of the darwin archive of that tag and its `sha256` from the file; `def install` puts `tara-brokerd` into `bin`; `service do`: `run [opt_bin/"tara-brokerd", "run"]`, `keep_alive true`, `log_path var/"log/tara-brokerd.log"`, `error_log_path` the same; `test do`: `system bin/"tara-brokerd", "version"` (or the usage, whichever exists). A missing sum → the script fails. `release.yml` gets a last job after `publish`: check out `master`, run the script, commit `Formula/tara-broker.rb` with the message `Formula: <tag>` and push to `master` (`GITHUB_TOKEN`, `contents: write` is already granted). Do not write `Formula/tara-broker.rb` by hand (the sums of a release cannot be known offline): the first release after this task creates it.
   Install on macOS: `brew tap EmpiresHQ/tara-broker https://github.com/EmpiresHQ/tara-broker && brew install tara-broker && brew services start tara-broker`.

**Tests:** `TestServiceInstallLinux` (the unit equals the embedded file, the two systemctl calls), `TestServiceInstallCopiesBinary` / `TestServiceInstallAlreadyInPlace`, `TestServiceInstallUnsupportedGOOS` (macOS points to Homebrew, other systems refused), `TestServiceUninstall` (unit gone, binary and state kept). For the formula: a shell test `scripts/formula_test.sh` run by `build.yml` (a sample `SHA256SUMS`: the exact urls, sums and version in the output; a missing sum fails), and `ruby -c` on the output when `ruby` is present.

**Accept:** `GOPROXY=off go test -race -count=1 ./cmd/...`, `sh scripts/formula_test.sh` and `sh scripts/check-imports.sh`

## E14-T4. The dashboard shows the next step

**Files:** `dashboard/services.go` (or the file that renders the services page), `dashboard/templates/services.html`, its test.

**Do**

1. When at least one service is connected and the store holds no token that is not revoked, the services page shows a box above the list: `Next: connect an agent`, the sentence `Run this in a terminal on this computer:` and the command `tara-brokerd agents install` in a `<code>` element with the copy button the "token created" page already uses. With a token present the box is not shown.
2. The dashboard runs nothing and writes nothing for this box.

**Tests:** `TestServicesShowsNextStep` (connected, no token: the box and the exact command), `TestServicesHidesNextStep` (a live token or a service not connected).

**Accept:** `GOPROXY=off go test -race -count=1 ./dashboard/` and `sh scripts/check-imports.sh`

## E14-T5. The page for agents (SENIOR)

**Files:** `INSTALL-AGENT.md` (new, repository root), `README.md` (first lines: "Give your agent this link: <the page>").

Written after T1–T4 are merged and released, by the senior, and tried once end to end on each system. The page talks to the agent, step by step, each with the exact command and what to check:

1. Find the system. **macOS:** `brew tap EmpiresHQ/tara-broker https://github.com/EmpiresHQ/tara-broker`, `brew install tara-broker`, `brew services start tara-broker` (no Homebrew → tell the owner to install it from brew.sh and stop). **Linux:** download `releases/latest/download/tara-broker-linux-<arch>.tar.gz` and `SHA256SUMS` with `curl -fsSL`, check the sum, unpack into a temp directory, `./tara-brokerd service install`. **Windows:** not supported yet; say so and stop.
2. Read the dashboard address from `addresses.json` in the state directory (`~/.local/state/tara-brokerd/`).
3. Generate the password, `printf '%s\n' "$PW" | tara-brokerd admin set-password`, show it to the owner once with the advice to keep it in a password manager.
4. Tell the owner: open the dashboard address, sign in with that password, connect the portals they want (Smart-ID on the phone), then say "done". Wait for that.
5. `printf '%s\n' "$PW" | tara-brokerd agents install -agent <itself> -everyone` (`claude`, `codex` or `hermes`); if it answers "no service is connected", go back to step 4.
6. Tell the owner to restart the agent; after the restart, call `list_services` to check.
What never to do: print a token, store the password anywhere, change anything outside what Homebrew installs, `~/.local/bin`, the service files and the agents' own config.

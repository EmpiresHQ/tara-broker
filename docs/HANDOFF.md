# Handoff: moving development to a new machine (2026-12-22)

This page is for the next lead agent. It covers where the work stands, what to do next and how the work is run. Read `docs/plan/README.md` and `docs/architecture.md` next. This page does not repeat them.

## Where things stand

- The last release is **v0.4.1** (fixes the Sotsiaalkindlustusamet inbox and the Rahvastikuregister notices). v0.4.0 brought: e-Perearstikeskus, Sotsiaalkindlustusamet, Rahvastikuregister and Maanteeamet; previewed and confirmed writes; ID card login on every portal (Linux); PIN1 and portal sessions encrypted, the broker locked after each start until the owner enters the password. Request maps: `docs/portals/`.
- First live writes happen only together with the owner, and an unclear result is never repeated. Done live: the advertising ban in Rahvastikuregister. Not sent live yet: lifting a ban, the research ban, a residence consent, the SKA inquiry and child leave, a question to the family doctor.
- Tara (`macos/`, `docs/mac-app.md`) came with v0.3.13. ID card login on a Mac is not built yet.
- Not yet checked by the owner in Tara: a Smart-ID login to the end, and start at login after a real log out and log in. The steps are in `docs/mac-app.md`.
- The macOS jobs need a GitHub `macos-26` runner. When none is free for about 15 minutes, GitHub cancels the job; rerun the failed jobs.
- No branch, worktree or stash holds unmerged work.

## Open work, in order

| Item | State | Waits on |
| --- | --- | --- |
| **E24-T4**: first live booking (SENIOR + owner) | Done on 2026-12-23, see "Measured by T4" in `docs/plan/E24-registry-booking.md`. **Never cancel the booked appointment**: the owner needs it. | — |
| **E24-T5**: `book` tool (CODER) | Done. A paid time was booked and cancelled live on 2026-12-27; the portal's error answers are not measured. | — |
| E24 "Later": change an appointment | Cancel is done (`cancel_appointment`). Change is not planned in detail. | — |
| **E21** e-Perearstikeskus | Released in v0.4.0: login, family doctor, conversations, sending a question. | The first real question is sent together with the owner. |
| **E22-T9**: first live doctor message | Done in code. | The owner sends the first message in person. Never send a test message alone. |
| E17 (ID card) | Released in v0.4.0 for Linux, every portal. | ID card login on a Mac: later. |
| E8 e-MTA; E23 settings and eID Easy | Later. | — |
| Small chores | `golang.org/x/net` is marked `// indirect` in `go.mod`; possibly auto-refresh skills after `brew upgrade` (an offer to the owner, not a decision). | — |

## How the work is run

- **Roles.**
  - The lead agent (SENIOR) plans and reviews, and does the live and judgement tasks.
  - CODER rows go to `pi` with model `opencode-go/deepseek-v4.1-flash`, one fresh session per task (prompt starts with `/new`).
  - Every CODER commit is reviewed by Codex `gpt-6.3-astra`, reasoning effort medium.
  - On the old box these ran in herdr panes. The setup is the owner's to recreate; do not change their pane layout.
- **Isolation.** Each task runs in its own worktree. Example: `git worktree add -b task/E24-T5 ../tara-broker-e24t5 master`. Merge to master locally after review, then remove the worktree and branch.
- **The review prompt always says:**
  - out of scope: symlink, TOCTOU and race hardening of files written in the user's home;
  - out of scope: races between the owner's own simultaneous dashboard actions.

  The owner rejected these findings.
- **Autonomy.** The owner's standing instruction is to run the pipeline without asking for each task. Push and release tags only when the owner asks.
- **Rule 10 questions.** If a coder stops on a rule-10 question (for example, a needed file is missing from Files), fix the plan in a `Plan:` commit and rerun the task.
- **`go test` guard.** Concurrent `go test -race ./...` runs from several agents took the old box down. Install the same wrapper as `/usr/local/bin/go`, in front of the real `go`, and never bypass it:

```sh
#!/bin/sh
REAL=/usr/sbin/go   # the real go binary
case "$1" in
  test)
    export GOMAXPROCS="${GOMAXPROCS:-2}" GOFLAGS="${GOFLAGS:+$GOFLAGS }-p=2"
    exec 9>>/tmp/go-test.lock
    flock -n 9 || { echo "go test: waiting for another go test on this machine" >&2; flock 9; }
    exec "$REAL" "$@" ;;
  *) exec "$REAL" "$@" ;;
esac
```

- **Gates.** Run these before a merge or release:
  - `gofmt -l .`
  - `go vet ./...`
  - `sh scripts/check-imports.sh` (no `time.Now` in packages; use the injected clock)
  - `GOOS=darwin GOARCH=arm64 go build ./...`
  - `go run ./internal/portalgen generate -check -release`
  - on a machine with a small `/tmp`, set `TMPDIR` to a folder on disk: a full `/tmp` fails the tests with `database or disk is full`
  - one full `go test -race -count=1 ./...`

  Run the full suite once, not in parallel; the reviewer usually runs it.

## Release

1. Run the gates.
2. Write the notes in English: what changed for the user, the update command (`brew upgrade tara-broker`), and any step needed after the update, such as `tara-brokerd agents install -skills-only`.
3. Tag and push: `git tag -a vX.Y.Z -F notes.md`, then `git push origin master vX.Y.Z`.
4. Watch CI. CI commits the Homebrew formula to master, so rebase the local master onto origin afterwards.

## Live daemon (Linux, systemd user unit)

- **Unit and binary.** The unit `~/.config/systemd/user/tara-brokerd.service` runs `~/.local/bin/tara-brokerd run`. A drop-in sets `TARA_BROKERD_MCP_ADDR`, `TARA_BROKERD_DASHBOARD_ADDR` and `TARA_BROKERD_EXTRA_HOSTS` to the machine's Tailscale address and name.
- **State.** All state is one SQLite database: `~/.local/state/tara-brokerd/broker.db`. It holds portal sessions, tokens, contacts and grants.
  - To move it: stop the daemon on the old box, copy the state directory, install the binary, then start the daemon on the new box.
  - If the Tailscale address changes, fix the drop-in and run `tara-brokerd agents install` again, so agents get the new MCP address.
- **Dev builds.** Build with:

  `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=dev-$(git rev-parse --short HEAD)" -o tara-brokerd ./cmd/tara-brokerd`

  Then stop the unit, `install -m 755` the binary over the old one, and start the unit. `dev-*` builds skip auto-update.
- **Reading the live database.** Copy `broker.db*` aside and read the copy. Opening the live file read-only hits locks or misses the WAL.
- **Legacy unit.** `tara-keepalive.service` on the old box is the old MVP keepalive. Do not carry it over.

## Rules that never relax

- Never print or log tokens, cookies, personal codes or portal response bodies. Fixtures are synthetic or sanitized shapes.
- **PIN1:** stored encrypted inside the broker only after a successful dashboard card login; never on the command line, in plain form in logs or audit, and the dashboard shows only "PIN stored: yes/no" and the entry form. Only one attempt.
- **PIN2:** never stored.
- No live portal calls from CODER tasks. Live writes (bookings, messages) happen only with the owner's explicit consent for that specific action.
- Never call a booking `create` twice. If it fails, check `appointments` before anything else.

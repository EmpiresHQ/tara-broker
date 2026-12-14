# E9. `tara-brokerd agents install`: connect the agents on this machine

The owner runs one command. It finds the AI agents installed for this user, asks which of them to connect and whose data each may read, creates one token per agent, registers the MCP server in each agent and installs the skill. Nobody copies a token by hand.

Order: T1, T2, T3. All three are for the CODER.

## Decisions (SENIOR)

- The command talks to the **running daemon** over the dashboard's HTTP port, with the admin password. It does not open the database: the daemon holds it exclusively. No Unix socket, because the daemon must also run on Windows.
- No HTML is parsed. The dashboard gets three small JSON routes for this (T1). They sit behind the same admin session, the same CSRF check, the same Host and Origin checks and the same login throttle as the pages.
- One token per agent, labelled with the agent's name and the time (`claude 2026-12-14 221805`), so one agent can be revoked without touching the others and the audit says who read what.
- The token never appears in a command line (other users of the machine can read command lines), in a log, or in an error. It is written only where the agent keeps its MCP configuration.
- Whose data an agent may read is the owner's choice every time. The command asks; it has no "everything" default that applies without a keypress.
- No new dependency. Go standard library only (`golang.org/x/term`, already used, for the password).
- The CODER never runs a real agent's program and never contacts a running daemon. Everything is tested against `httptest` and an injected runner.

## New packages

Add both rows to the package table in `docs/plan/contracts.md` section 1, so that `scripts/check-imports.sh` accepts them:

| Package | May import (inside the module) |
|---------|--------------------------------|
| `skills` | nothing |
| `agents` | `skills` |

`cmd/tara-brokerd` may additionally import `agents`. `dashboard` imports nothing new.

## E9-T1. JSON routes of the dashboard for the installer

**Files:** `dashboard/api.go`, `dashboard/api_test.go`, `dashboard/dashboard.go` (routes, one option), `daemon/daemon.go` (passes the option), `docs/plan/contracts.md` (the option).

**Do**

1. `dashboard.Options` gets `MCPURL string`: the address agents connect to, as `daemon.Info` reports it. `daemon.Run` fills it. Empty is allowed (tests); then the route below returns an empty string.
2. `POST /api/login`, body `{"password": "..."}`. It goes through exactly the code path of the login form: the same throttle, the same session, the same cookie. It is exempt from the CSRF check in the way the login form's first step is protected today — if the form requires a pre-session CSRF value, this route does not, because it is protected by the Origin check instead. Answers: `200 {"csrf": "<the session's CSRF value>"}` with the session cookie; `401 {"error": "wrong password"}`; `429 {"error": "too many attempts", "retry_after_seconds": N}`; `400` for a body that is not this JSON object.
3. `GET /api/grants` (admin session required, else `401 {"error": "not logged in"}`): `200 {"mcp_url": "...", "services": [{"name", "title", "connected": bool, "actors": [{"id", "name", "relation"}]}]}`. The services and actors are exactly those the form on the Tokens page offers, in the same order. A service that is not connected has an empty `actors` list.
4. `POST /api/tokens` (admin session, CSRF value in the header `X-CSRF-Token`), body `{"label": "...", "grants": [{"service": "...", "actor": "..."}]}`. It validates and creates through exactly the code the Tokens form uses, including its audit entry. Answers: `200 {"id": "...", "token": "tb_..."}`; `400 {"error": "..."}` with the form's validation message; `403` for a missing or wrong CSRF value.
5. Revoking uses the existing `POST /tokens/{id}/revoke` form route; nothing new.
6. All three routes pass through the existing Host and Origin middleware unchanged. JSON answers carry `Content-Type: application/json` and `Cache-Control: no-store`. Request bodies are limited to 64 KiB and unknown JSON fields are refused.
7. The token appears in the answer of `POST /api/tokens` and nowhere else: not in the log, not in the audit.

**Tests:** `TestAPILogin` (right password: cookie and csrf; the csrf works on the next call), `TestAPILoginWrongPassword`, `TestAPILoginThrottled` (after the form's limit of wrong attempts the route answers 429, and so does the form: one shared throttle), `TestAPILoginForeignOrigin` (403), `TestAPIGrantsNeedsSession`, `TestAPIGrants` (two services, one connected with two actors, one not connected; exact JSON), `TestAPICreateToken` (the returned token authenticates in the store and carries exactly the requested grants; an audit entry exists and does not contain the token), `TestAPICreateTokenNeedsCSRF`, `TestAPICreateTokenRefusesUnknownActor`, `TestAPICreateTokenRefusesUnknownField`, `TestAPITokenNotLogged` (the logger's output for a successful creation does not contain the token).

**Accept:** `go test -race -count=1 ./dashboard/ ./daemon/`

## E9-T2. Packages `skills` and `agents`

**Files:** `skills/skills.go`, `agents/agents.go`, `agents/claude.go`, `agents/codex.go`, `agents/hermes.go`, `agents/pi.go`, `agents/*_test.go`.

**Do**

1. `package skills`: `//go:embed tara-broker/SKILL.md` into `var TaraBroker string`. Nothing else.
2. `package agents`:

   ```go
   // Env is everything an agent adapter may touch. Tests replace all of it.
   type Env struct {
       Home     string                                  // the user's home directory
       LookPath func(name string) (string, error)      // exec.LookPath
       Run      func(ctx context.Context, stdin string, name string, args ...string) error
   }

   // Agent is one supported AI agent.
   type Agent struct {
       Name     string // "claude", "codex", "hermes", "pi"
       Title    string // "Claude Code", "Codex", "Hermes", "pi"
       // Note is shown to the owner after a successful install; empty for most.
       Note string
       detect   func(Env) bool
       install  func(ctx context.Context, env Env, mcpURL, token string) error
       skillDir func(Env) string
   }

   func All() []Agent                       // fixed order: claude, codex, hermes, pi
   func (a Agent) Detected(env Env) bool
   func (a Agent) Install(ctx context.Context, env Env, mcpURL, token string) error
   const ServerName = "tara-broker"
   ```

   `Install` registers the MCP server first and writes the skill second; it returns the first error. Writing the skill means `MkdirAll(<skillDir>/tara-broker, 0o755)` and writing `SKILL.md` (0o644) with the embedded text. Installing twice gives the same result as installing once, with the new token.
3. The adapters. `Run` is given the token only on `stdin`, never in `args`.

   | Agent | Detected when | MCP server | Skill directory |
   |-------|---------------|------------|-----------------|
   | claude | `LookPath("claude")` succeeds | `Run(ctx, "", "claude", "mcp", "remove", "--scope", "user", "tara-broker")` with its error ignored, then `Run(ctx, <json>, "claude", "mcp", "add-json", "--scope", "user", "tara-broker", "-")` where `<json>` is `{"type":"http","url":"<mcpURL>","headers":{"Authorization":"Bearer <token>"}}` | `<Home>/.claude/skills` |
   | codex | `LookPath("codex")` succeeds | `Run(ctx, "", "codex", "mcp", "remove", "tara-broker")` with its error ignored, then `Run(ctx, "", "codex", "mcp", "add", "tara-broker", "--url", <mcpURL>, "--bearer-token-env-var", "TARA_BROKER_TOKEN")` | `<Home>/.codex/skills` |
   | hermes | the directory `<Home>/.hermes` exists | files, see 4 | `<Home>/.hermes/skills/productivity` |
   | pi | the directory `<Home>/.pi/agent` exists | file, see 5 | `<Home>/.pi/agent/skills` |

   Codex reads the token from an environment variable and offers no other way, so the codex adapter cannot deliver the token. Its `Note` is: `Codex reads the token from the environment variable TARA_BROKER_TOKEN. Set it where Codex starts from.` The command (T3) shows the token for this agent once.
4. Hermes keeps the secret in `<Home>/.hermes/.env` and the server in `<Home>/.hermes/config.yaml`.
   - `.env`: set the line `MCP_TARA_BROKER_API_KEY=<token>`: replace an existing line with that key, else append. Every other line is kept byte for byte. The file is created with mode 0o600 when missing and keeps its mode otherwise.
   - `config.yaml`: if the file already contains a line that is exactly `  tara-broker:` (two spaces) inside the top-level `mcp_servers:` block, the block of that server (that line and the following lines indented by four or more spaces) is replaced; otherwise the server is added as the first entry under the top-level line `mcp_servers:`; if there is no such line, `mcp_servers:` and the entry are appended to the end of the file. The entry is exactly:

     ```yaml
       tara-broker:
         url: <mcpURL>
         headers:
           Authorization: Bearer ${MCP_TARA_BROKER_API_KEY}
     ```

     Every other line of the file is kept byte for byte. Put this comment above the function: `// shortcut: edits config.yaml as text because the module has no YAML library; upgrade to a real parser if Hermes changes the layout of mcp_servers.`
   - Both files are written to a temporary file in the same directory and renamed, so a crash cannot leave half a file.
5. pi keeps servers in `<Home>/.pi/agent/mcp.json`: `{"mcpServers": {<name>: {...}}}`. Read it (a missing file is `{}`), set `mcpServers["tara-broker"]` to `{"url": "<mcpURL>", "headers": {"Authorization": "Bearer <token>"}}`, keep every other server and every other top-level key exactly, write it back indented by two spaces through a temporary file and a rename. The file is created with mode 0o600 when missing and keeps its mode otherwise. A file that is not a JSON object is an error and is not overwritten.
6. No error returned by this package contains the token. An error of `Run` is wrapped with the program's name only.

**Tests:** `TestAllOrder`; `TestDetect` (each agent, present and absent); `TestClaudeInstall` (the runner sees remove then add-json; the JSON on stdin is exact; the token is in no argument); `TestClaudeInstallRemoveFailureIgnored`; `TestCodexInstall` (exact arguments; the token is neither in arguments nor on stdin); `TestHermesEnvNewFile`, `TestHermesEnvReplacesLine`, `TestHermesEnvKeepsOtherLines`; `TestHermesConfigNoBlock`, `TestHermesConfigExistingBlock` (another server stays byte for byte), `TestHermesConfigReplacesOwnEntry` (installing twice leaves one entry), `TestHermesFileModes`; `TestPiNewFile`, `TestPiKeepsOtherServers`, `TestPiReplacesOwnEntry`, `TestPiRefusesBrokenFile` (the file is unchanged afterwards); `TestSkillWritten` (each agent: the file is at the path of the table and equals `skills.TaraBroker`); `TestInstallStopsWhenRegisterFails` (no skill is written); `TestErrorsCarryNoToken` (every failing path: runner error, unwritable directory, broken file).

**Accept:** `go test -race -count=1 ./agents/ ./skills/` and `scripts/check-imports.sh`

## E9-T3. The command

**Files:** `cmd/tara-brokerd/agents.go`, `cmd/tara-brokerd/agents_test.go`, `cmd/tara-brokerd/main.go` (dispatch and usage), `deploy/README.md`, `skills/tara-broker/INSTALL.md`.

**Do**

1. `tara-brokerd agents install [--dashboard URL] [--agent NAME]... [--dry-run]`.
   - `--dashboard`: the dashboard's address. Default: `http://` + the environment variable `TARA_BROKERD_DASHBOARD_ADDR` when set, else `http://127.0.0.1:8788`.
   - `--agent`: connect only the named agents (repeatable). A name that is not supported, or not detected, is an error before anything is created.
   - `--dry-run`: do everything up to and including the questions, print what would be done, create and change nothing.
2. The steps, in this order:
   1. Detect. Print one line per supported agent: found or not found. If none is found, say so and exit 1.
   2. Ask for the admin password with the existing `readPassword` helper and log in through `POST /api/login`. The request carries `Origin` equal to the dashboard address. A wrong password, a throttle answer and an unreachable dashboard each end with a plain sentence and exit 1; the unreachable case says that the daemon must be running and names the address tried.
   3. `GET /api/grants`. If no service is connected, say that the owner must log in on the dashboard first, and exit 1.
   4. Without `--agent`: ask which of the found agents to connect, as a numbered list; the answer is numbers separated by spaces or commas, or `all`. An empty answer is asked again.
   5. Ask whose data the agents may read: a numbered list of every actor of every connected service (`health: <name> (<relation>)`); the answer is numbers or `all`. An empty answer is asked again. The same grants are given to every agent chosen.
   6. For each chosen agent, in order: create a token labelled with the agent's name and the time (the store refuses a label that was ever used, also by a revoked token, so the bare name would make a second run or a retry impossible) through `POST /api/tokens`, then `Agent.Install` with `mcp_url` from step 3. If the install fails, revoke the token just created through `POST /tokens/{id}/revoke` and go on with the next agent. Print one line per agent: `connected`, or `failed: <reason>`.
   7. For an agent with a `Note`, print the note; for codex also print the token once, on its own line, after the sentence `Shown once:`.
   8. End with one sentence: agents that were already running must be restarted to see the new server. Exit 0 when every chosen agent was connected, else 1.
3. Questions are read from standard input and written to standard error; results go to standard output. Input and output are injected into the function that does the work, like `run` in `main.go`, so the tests need no terminal. The password prompt keeps using the terminal through `readPassword`; for tests the function that reads the password is a parameter.
4. The token is printed only in the codex case of step 7. No error message contains a token or the password.
5. `usage` in `main.go` lists the command. `deploy/README.md` gets a short section "Connecting agents". `skills/tara-broker/INSTALL.md` is rewritten to be short: on the machine where the daemon runs, the owner runs `tara-brokerd agents install`; the manual way (the MCP address, the header, where the skill goes) stays as a second section for agents on other machines.

**Tests** (against an `httptest` server that implements the three routes and the revoke route, and a fake `agents.Env`): `TestInstallHappyPath` (two agents found, both chosen, two tokens with the right labels and grants, both installed, exit 0); `TestInstallNothingFound`; `TestInstallWrongPassword`; `TestInstallThrottled`; `TestInstallDashboardDown` (the message names the address); `TestInstallNothingConnected`; `TestInstallAgentFlagUnknown`, `TestInstallAgentFlagNotDetected` (no request creates a token); `TestInstallEmptyAnswerAsksAgain`; `TestInstallChoosesSubset` (answer `2`: only the second agent gets a token); `TestInstallRevokesOnFailure` (the runner fails for one agent: its token is revoked, the other agent is connected, exit 1); `TestInstallDryRun` (no token request, no runner call, no file); `TestInstallCodexShowsTokenOnce`; `TestInstallOutputCarriesNoSecrets` (for every agent except codex neither the token nor the password is in standard output or standard error); `TestInstallSendsOriginAndCSRF`.

**Accept:** `go test -race -count=1 ./...`

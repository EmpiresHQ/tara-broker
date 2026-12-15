# E13. Token permissions per tool: which tools, read or write

**Executor: CODER.** Three tasks, in order. Goes after E12 (written for `eesti`, works for every service).

## Decisions (SENIOR, from the owner's words of 2026-12-15)

- This changes the E10 decision "no finer level than read / read and write". The owner now wants a token to be limited to chosen tools of a service, each with read or write access ("not only where it may go, but read and write too").
- The limit lives on a grant (one token, one service, one identity), next to `Write`: `Grant.Tools`. `nil` means **every tool**, with `Grant.Write` deciding writes exactly as today, so every existing token and the installer's tokens keep working unchanged. A non-nil list means **only these tools**; each entry says whether that tool may write. A tool missing from the list is refused, including a tool a later version adds.
- For a grant with a list, a tool with `Write: true` runs only when its entry has `Write`; a read tool runs when it has an entry at all. `Grant.Write` of such a grant is stored as "any entry writes" and is used only for display and `list_services`.
- Meta tools (`list_services`, `describe_service`, `login_status` and the like) are never limited by the list.
- A tool name is the name in `service.Tool.Name`. The store does not check names against the services (a daemon may run without a service for a while); the dashboard does.

---

## E13-T1. Store: the tool list of a grant

**Files:** `store/schema.go`, `store/store.go`, `store/tokens.go`, `store/tokens_test.go`, `store/store_test.go`.

**Do**

1. Schema version 3, the same way E10-T1 added version 2 (its own constant, one immediate transaction, a database above 3 refused with the existing error):
   ```sql
   CREATE TABLE grant_tools (
     token_id INTEGER NOT NULL, service TEXT NOT NULL, principal_id TEXT NOT NULL, actor_id TEXT NOT NULL,
     tool TEXT NOT NULL, write INTEGER NOT NULL DEFAULT 0 CHECK (write IN (0, 1)),
     PRIMARY KEY (token_id, service, principal_id, actor_id, tool),
     FOREIGN KEY (token_id, service, principal_id, actor_id) REFERENCES grants(token_id, service, principal_id, actor_id) ON DELETE CASCADE
   );
   ALTER TABLE grants ADD COLUMN limited INTEGER NOT NULL DEFAULT 0 CHECK (limited IN (0, 1));
   ```
   `limited = 1` is a grant with a list (an empty list is not allowed, see 3).
2. `type ToolAccess struct{ Name string; Write bool }`; `Grant` gets `Tools []ToolAccess // nil: every tool`. Every existing `Grant` literal keeps compiling and means what it meant.
3. `insertGrants` writes `limited` and the rows of `grant_tools`. A non-nil empty list, an empty or repeated tool name, or a name longer than 80 bytes → the existing user error path, nothing written. `GrantsOf` returns `Tools` (nil for `limited = 0`, sorted by name otherwise). `ReplaceGrants` and `CreateToken` keep their signatures; the cascade removes old tool rows.

**Tests:** `TestMigrateV2ToV3` (a version-2 database with a token and a grant: the grant has `Tools == nil` after opening, `schema_version` is `3`), `TestOpenNewDatabaseIsV3`, `TestOpenRefusesNewerSchema` (version 4), `TestGrantToolsRoundTrip`, `TestGrantToolsNilMeansAll`, `TestGrantToolsInvalid` (empty list, empty name, repeated name: nothing written), `TestReplaceGrantsReplacesTools`, `TestRevokeKeepsNoOrphanTools` (a deleted grant leaves no `grant_tools` row).

**Accept:** `go test -race -count=1 ./store/` and `GOPROXY=off go build ./...`

## E13-T2. Router: the tool list is checked

**Files:** `router/authz.go`, `router/tools_call.go`, `router/tools_meta.go`, their tests.

**Do**

1. `authz.go`: `func (a agent) mayCall(service, principalID, actorID string, tool service.Tool) bool`: the grant `hasGrant` would find (same rules for an empty `actorID`); `Tools == nil` → true for a read tool, `g.Write` for a write tool; otherwise the entry named `tool.Name` must exist, and for a write tool have `Write`.
2. `call`: replace the two `mayWriteAs` checks (before queueing and at execution time) with `mayCall`. A refusal: `tara.Errf(tara.CodeDenied, "this token may not use this tool")` when the tool is missing from the list, the existing `"this token may only read here"` when only the write is missing; the same audit row of kind `denied` as today; the handler does not run. `mayActAs` stays as it is and is checked first.
3. `describe_service`: a tool that `mayCall` refuses for every identity the token is granted under the current principal is left out of `tools`. The `access` field keeps saying what the tool is (`read`/`write`).
4. `list_services`: the actor's `write` stays `mayWriteAs` (true when the grant's `Write` is set, which for a limited grant means some entry writes).

**Tests:** `TestToolNotInListDenied` (the exact message, the handler not called, one `denied` audit row), `TestToolInListRuns`, `TestWriteToolNeedsWriteEntry` (an entry without `Write` → "this token may only read here"), `TestNilListBehavesAsBefore` (the E10 tests still pass unchanged), `TestToolListIsPerActor` (the person may call a tool, a child may not), `TestToolListCheckedAgainAtExecution` (the list loses the tool between queueing and execution), `TestDescribeHidesForbiddenTools`, `TestMetaToolsNotLimited`.

**Accept:** `go test -race -count=1 ./router/ ./services/...` and `sh scripts/check-imports.sh`

## E13-T3. Dashboard: choosing tools in the creation and edit forms

**Files:** `dashboard/dashboard.go`, `dashboard/tokens.go`, `dashboard/tokens_test.go`, `dashboard/templates/tokens.html`, `dashboard/templates/token_edit.html`, `dashboard/templates/token_created.html`, `daemon/daemon.go`, `scripts/check-imports.sh` (the `dashboard` row gets `service`). `docs/plan/contracts.md` is NOT yours: the senior has already added `service` to the `dashboard` row. `dashboard/api.go` is not changed: the installer keeps creating grants with `Tools == nil`.

**Do first:** today the dashboard knows no tools: it has only `tara.Broker`, and the tool list lives in `router.Options.Services`. Add `Services []service.Provider` to `dashboard.Options` (optional: `nil` means no tool rows, every grant stays "All tools"), keep a map by `Name()` in `Dashboard`, and pass the same `providers` slice the router gets in `daemon.Run`.

**Do**

1. Under every identity of the grant form (creation and edit), a `<details>` "Tools" block: a checkbox `All tools` (form field `alltools`, the same value as the identity's `grant` checkbox), ticked by default; and one row per tool of the service (`Tools()` of the provider with that service name, in its order; a service without a provider shows no rows): the tool's name, its description's first sentence, a checkbox `Use` (field `tool`, value `<grant value>|<tool name>`) and, only for a tool with `Write`, a checkbox `May write` (field `toolwrite`, the same value). The form's existing `May write` checkbox of the identity applies only with `All tools`.
2. Parsing: `All tools` ticked → `Tools: nil`, `Write` from the identity's checkbox, any `tool` values for that identity ignored. Not ticked → `Tools` from the `tool` values, `Write` of an entry from `toolwrite`; `Grant.Write` = any entry writes. Errors, each 400 with the form and nothing saved: no tool chosen (`Choose at least one tool, or tick "All tools".`), a tool the service does not have (`A tool is unknown to this service. Reload the page.`), `toolwrite` without `tool` or on a read tool (`Write access needs the tool to be chosen and to be a writing tool.`).
3. The edit form shows the token's lists ticked as stored. A stored entry whose tool the service no longer has is listed under `Kept as they are:` and kept on save.
4. Wherever a grant is shown, a limited one ends with its tools: `eesti: Mari Maasikas (SELF), tools: person (read), tax_debt (read)`; an unlimited one as today (`read` / `read and write`).

**Tests:** `TestCreateTokenAllToolsByDefault` (`Tools == nil`), `TestCreateTokenWithToolList` (exact `Tools`, `Write` per entry, `Grant.Write`), `TestCreateTokenNoToolChosen`, `TestCreateTokenUnknownTool`, `TestCreateTokenToolWriteOnReadTool`, `TestEditShowsToolList`, `TestEditChangesToolList`, `TestEditKeepsUnknownStoredTool`, `TestTokensPageShowsTools`, `TestToolFormEscapes` (a description with `<`), `TestNoServicesNoToolRows` (`Options.Services` nil: the form is the E10 form), `TestDaemonPassesProvidersToDashboard`.

**Accept:** `GOPROXY=off go test -race -count=1 ./...` and `sh scripts/check-imports.sh`

---

## Additions (SENIOR, 2026-12-15, answers to the coder's questions)

1. **E13-T1 may also edit `dashboard/tokens.go` and `router/http_test.go`**, only to keep them compiling now that `store.Grant` holds a slice and is no longer comparable: key the `seen` map of `dashboard/tokens.go` by a comparable struct of service, principal and actor (the duplicate rule is about that triple, as `insertGrants` says), and compare grants field by field (or with `reflect.DeepEqual`) in `router/http_test.go`. No change of behaviour.
2. **E13-T1 may also edit `dashboard/api_test.go` and `dashboard/tokens_test.go`**, with the same limit as Addition 1: comparisons that keep compiling, every assertion they made before kept (read-only stays asserted).
3. **E13-T3 builds on the grant form as it is now** (commit "Dashboard: grants grouped by person", the `grant-form` and `access` templates at the end of `templates/layout.html`, the `.pick*` and `.person`/`.svc` styles). Keep that look:
   - The tools block of a person goes inside that person's `<div class="pick">`, after the two labels, as `<details class="pick-tools"><summary>All tools</summary>…</details>` (the summary reads `All tools` or `N tools` as chosen; make `.pick` wrap so the details take the full row width under the person). Inside: the `All tools` checkbox, then one row per tool styled like `.pick` rows (name in `<code>`, the first sentence of the description in `.meta`, the `Use` box and, for a writing tool only, the `write` box on the right).
   - Wherever grants are listed (`access` template), a limited grant shows its tools instead of the service chip alone: `<span class="svc">health: prescriptions, visits</span>`, with ` · write` and the `write` class when an entry writes. Update `hasGrant` in `tokens_test.go` only if the markup it reads changes.
   - E13-T3 may edit `templates/layout.html`, `static/style.css`, `dashboard/people.go` and `dashboard/people_test.go` for this.
4. **E13-T3 may also edit `daemon/daemon_test.go` and `daemon/e2e_test.go`**, only for `TestDaemonPassesProvidersToDashboard` and for the form fields of the grant form (`alltools`) the end-to-end test sends.

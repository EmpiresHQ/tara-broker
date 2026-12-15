# E10. Token permissions: read and write, and editing a token

**Executor: CODER.** Three tasks, in order.

## Decisions (SENIOR, from the owner's words of 2026-12-14 and 2026-12-15)

- What an agent may do is decided by its token. The owner gives a token **read** access or **read and write** access; there is no finer level than that (no per-tool or per-endpoint permission).
- The permission is a property of a grant: one token, one service, one identity. So a token may write for the owner and only read for a child. A token created without the choice reads only.
- A tool says itself whether it changes something on the portal (`service.Tool.Write`). A tool that only reads is `Write: false`, whatever HTTP method it uses: the slot search of digiregistratuur is a POST and a read.
- The router refuses a write tool for a grant without write access. No owner confirmation step exists.
- A token can be edited after it was created: identities and the write permission can be added and removed. The token string does not change. An edit takes effect on the agent's next call.
- Not in this epic: renaming a token, any tool that writes (booking and the like), a write choice in `tara-brokerd agents install` (it keeps creating read-only tokens).

---

## E10-T1. Store: write flag on a grant, replacing the grants of a token

**Files:** `store/schema.go`, `store/store.go`, `store/tokens.go`, `store/tokens_test.go`, `store/store_test.go`.

**Do**

1. Schema version 2. A database at version 1 is migrated in one immediate transaction: `ALTER TABLE grants ADD COLUMN write INTEGER NOT NULL DEFAULT 0 CHECK (write IN (0, 1))`, then `schema_version` becomes `'2'`. A new database gets version 1 and then the same step, in the same `Open`. `migrate` accepts version 2, upgrades 0 and 1, and refuses anything above 2 with the existing "database is newer than this binary" error. Keep `schemaV1` as it is; add the step as its own constant.
2. `type Grant struct{ Service, PrincipalID, ActorID string; Write bool }`. `insertGrants` stores `Write`; `GrantsOf` returns it. Every existing caller keeps compiling: a `Grant` literal without `Write` is a read-only grant.
3. `func (s *Store) ReplaceGrants(tokenID int64, grants []Grant, at int64, audit *AuditRow) error`: in one write transaction, return `ErrNotFound` when the token does not exist or is revoked; otherwise delete every grant of the token, insert `grants` (an empty list is allowed and leaves the token with no access) and insert the audit row. The same validation of a grant that `CreateToken` applies (use the same helper). On any error nothing changes.

**Tests:** `TestMigrateV1ToV2` (build a version-1 database with a token and two grants by running `schemaV1` by hand, open it, both grants are there with `Write == false`, `schema_version` is `2`), `TestOpenNewDatabaseIsV2`, `TestOpenRefusesNewerSchema` (version 3), `TestGrantWriteRoundTrip`, `TestReplaceGrants` (the new set exactly, the audit row, token id/label/hash unchanged), `TestReplaceGrantsEmpty`, `TestReplaceGrantsRevoked` and `TestReplaceGrantsUnknown` (`ErrNotFound`, nothing changed, no audit row), `TestReplaceGrantsAtomic` (a list with one invalid grant changes nothing).

**Accept:** `go test -race -count=1 ./store/` and `GOPROXY=off go build ./...`

## E10-T2. Tools say whether they write; the router checks the grant

**Files:** `service/service.go`, `router/authz.go`, `router/tools_call.go`, `router/tools_meta.go`, their tests, `tara/taratest` only if a test helper needs the new field.

**Do**

1. `service.Tool` gets `Write bool // the tool changes something on the portal; needs a grant with write access`. No tool of `services/health` sets it.
2. `router/authz.go`: `func (a agent) mayWriteAs(service, principalID, actorID string) bool`, with the same rules as `mayActAs` (an empty `actorID` means the principal) and true only when that grant has `Write`.
3. `call`: when the tool has `Write` and `mayWriteAs` is false, refuse with `tara.Errf(tara.CodeDenied, "this token may only read here")`. Do it in both places where `mayActAs` is checked today: before the call is queued and again at execution time, with the audit row written the same way as for the "not allowed to act as this identity" refusal next to it (kind `denied`). The tool's handler must not run.
4. `describe_service`: every tool gets `"access": "read"` or `"access": "write"`. `list_services`: every actor gets `"write": true|false`, the permission of this token for that identity. Update the output schemas of both meta tools to match.
5. A read tool is never affected by the flag: a grant with or without `Write` runs it as before.

**Tests** (with a fake provider that has one read tool and one write tool): `TestWriteToolDeniedWithoutWriteGrant` (code `denied`, the exact message, the handler was not called, one audit row of kind `denied`), `TestWriteToolAllowedWithWriteGrant`, `TestWriteGrantIsPerActor` (write for the principal, read for a child: the write tool as the child is denied, as the principal it runs), `TestWriteCheckedAgainAtExecution` (the grant loses `Write` between queueing and execution, in the way the existing test for `mayActAs` at execution time does it), `TestReadToolIgnoresWriteFlag`, `TestDescribeServiceShowsAccess`, `TestListServicesShowsWrite`.

**Accept:** `go test -race -count=1 ./service/ ./router/ ./services/...` and `sh scripts/check-imports.sh`

## E10-T3. Dashboard: write checkbox and the edit page of a token

**Files:** `dashboard/tokens.go`, `dashboard/tokens_test.go`, `dashboard/templates/tokens.html`, `dashboard/templates/token_edit.html` (new), `dashboard/templates/token_created.html`, `dashboard/dashboard.go` (routes). `dashboard/api.go` is not changed: the installer keeps creating read-only tokens.

**Do**

1. Creation form (`/tokens`): next to the checkbox of every identity (form field `grant`, unchanged) a second checkbox `May write` (form field `write`, the same value as the `grant` checkbox beside it). A `write` value without the matching `grant` value is an error: 400 and the form with `Write access needs the identity to be chosen too.` Nothing is created.
2. Everywhere a grant is shown (the tokens table, the "token created" page) it ends with `read` or `read and write`, for example `health: Mari Maasikas (SELF), read and write`.
3. The tokens table gets a link `Edit` in the row of every token that is not revoked: `GET /tokens/{id}/edit`.
4. `GET /tokens/{id}/edit` (session needed): 404 for an unknown or revoked token or an id that is not a number. Otherwise `token_edit.html`: heading `Edit token`, the label as plain text (it cannot be changed), the same blocks of services and identities as the creation form with both checkboxes ticked according to the token's grants, a button `Save` and a link `Cancel` back to `/tokens`. Below the form, when the token has grants the form cannot show (a service that is not connected, or a principal other than the one the service is connected as now), a list of them under `Kept as they are:`.
5. `POST /tokens/{id}/edit` (session and CSRF): the same parsing and the same error texts as the creation form, except that choosing no identity is allowed. The new set of grants is: every grant the form could not show, unchanged, plus what the form sent. Save with `store.ReplaceGrants` and the audit row `{Kind: "admin", Agent: "admin", Tool: "edit-token", Outcome: "ok"}`. `ErrNotFound` → 404. Then redirect to `/tokens`.
6. The token string and its hash are never shown or changed by an edit.

**Tests:** `TestCreateTokenWithWrite`, `TestCreateTokenWriteWithoutGrant` (400, the sentence, no token), `TestTokensPageShowsAccess`, `TestEditPageShowsCurrentGrants` (ticked boxes match the store), `TestEditPageNotFound` (unknown, revoked, not a number), `TestEditTokenAddsAndRemoves` (the store holds exactly the new set; the audit row; `FindToken` with the old hash still finds the token), `TestEditTokenTogglesWrite`, `TestEditTokenKeepsHiddenGrants` (a grant of another principal and a grant of a disconnected service survive an edit), `TestEditTokenAllowsEmpty`, `TestEditTokenNeedsCSRF`, `TestEditTokenRevoked` (404, nothing changed), `TestEditEscapes` (a label and an identity name with `<` are escaped).

**Accept:** `go test -race -count=1 ./dashboard/` and `sh scripts/check-imports.sh`

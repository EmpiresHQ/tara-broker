# E1. Repository layout

**Executor: CODER for T1 and T2, SENIOR for T3** (it downloads modules, which the CODER may not do). Three small mechanical tasks. After this epic the old code lives under `mvp/` and still builds, and the new packages exist as empty shells.

## E1-T1. Move the MVP under `mvp/`

**Goal:** get the old code out of the way without changing what it does.

**Files:** everything currently in `main.go` and `internal/`; `go.mod`. This task and E7-T8 are the only exceptions to the rule "never edit `mvp/`".

**Do**
1. Run exactly:
   ```
   mkdir mvp
   git mv main.go mvp/main.go
   git mv internal mvp/internal
   ```
2. In every `.go` file under `mvp/`, replace the import prefix `github.com/EmpiresHQ/tara-broker/internal/` with `github.com/EmpiresHQ/tara-broker/mvp/internal/`. Use:
   ```
   grep -rl 'tara-broker/internal/' mvp | xargs sed -i 's#tara-broker/internal/#tara-broker/mvp/internal/#g'
   ```
3. Change nothing else in those files. Do not reformat them.
4. In `go.mod` change the line `go 1.22` to `go 1.26.0`.
5. `scripts/check-imports.sh` does not exist yet: for this task the global rule about it does not apply.

**Tests:** none new. The existing tests must still pass.

**Accept**
```
go build ./... && go test -count=1 ./mvp/... && test ! -e internal && test ! -e main.go
```

**Do not**
- Do not fix, tidy or modernise anything in the old code.
- Do not rebuild or restart the running `tara-broker` binary or the `tara-keepalive` service. This task only moves source files.

## E1-T2. Empty packages and the import check

**Goal:** create the new package directories and the script that keeps their imports honest.

**Files:** `store/doc.go`, `tara/doc.go`, `service/doc.go`, `services/health/doc.go`, `router/doc.go`, `dashboard/doc.go`, `daemon/doc.go`, `testutil/fakeportal/doc.go`, `tara/taratest/doc.go`, `cmd/tara-brokerd/main.go`, `scripts/check-imports.sh`.

**Do**
1. Each `doc.go` contains only a package comment (one sentence taken from the "Responsible for" column of the package table in `docs/architecture.md`) and the `package` line. Package names are in contracts section 1.
2. `cmd/tara-brokerd/main.go`:
   ```go
   // Command tara-brokerd is the singleton daemon.
   package main

   import (
   	"fmt"
   	"os"
   )

   func main() {
   	fmt.Fprintln(os.Stderr, "tara-brokerd: not implemented yet")
   	os.Exit(1)
   }
   ```
3. `scripts/check-imports.sh` is a POSIX `sh` script that exits non-zero and prints the offending file when any of these is true:
   - a `.go` file outside `mvp/` contains the string `tara-broker/mvp/`;
   - a **non-test** `.go` file in a package directory imports a package of this module that contracts section 1 does not allow for that directory. Implement it as one `grep` per row of the table. Example for `store/`: fail if any non-test file under `store/` contains `"github.com/EmpiresHQ/tara-broker/`.
   - a `_test.go` file imports a package of this module other than the ones its directory may import plus the test exceptions listed under the table in contracts section 1.
   - a non-test `.go` file outside `tara/taratest/` imports `tara/taratest`, or outside `testutil/` imports `testutil/fakeportal`.
   - a non-test `.go` file outside `mvp/`, `testutil/` and `tara/taratest/`, and other than `tara/clock.go`, contains `time.Now(`, `time.Sleep(`, `time.After(`, `time.NewTimer(` or `time.Tick(`.
4. Make the script executable (`chmod +x`).

**Tests:** none.

**Accept**
```
go build ./... && go vet ./... && sh scripts/check-imports.sh
```

**Do not** add any type or function yet.

## E1-T3. Dependencies (SENIOR)

**Goal:** pin the three new modules and fill the module cache, so that the CODER can work with `GOFLAGS=-mod=mod GOPROXY=off` and never needs the network.

**Files:** `go.mod`, `go.sum`, `store/deps.go`, `router/deps.go`, `cmd/tara-brokerd/deps.go`.

**Do**
1. Run:
   ```
   go get modernc.org/sqlite@v1.64.0
   go get github.com/modelcontextprotocol/go-sdk@v1.9.1
   go get golang.org/x/term@v0.49.0
   ```
2. So that `go mod tidy` keeps them, create `store/deps.go`:
   ```go
   package store

   import _ "modernc.org/sqlite" // SQLite driver, registered as "sqlite"
   ```
   and `router/deps.go`:
   ```go
   package router

   import _ "github.com/modelcontextprotocol/go-sdk/mcp"
   ```
   and `cmd/tara-brokerd/deps.go`:
   ```go
   package main

   import _ "golang.org/x/term"
   ```
3. Run `go mod tidy`, then `go mod download all` so that every transitive dependency is in the cache.
4. Check that the pinned versions exist and that `go build ./...` works with `GOPROXY=off`.

**Accept**
```
go build ./... && grep -q 'modernc.org/sqlite v1.64.0' go.mod && grep -q 'modelcontextprotocol/go-sdk v1.9.1' go.mod
```

**Do not** run `go get -u`. Do not add any other module. If `go get` changes the `go` line in `go.mod` to a higher version, keep what it wrote and note it in the commit message.

Package comment for `testutil/fakeportal/doc.go` (the architecture document has no entry for it): `// Package fakeportal is an in-memory stand-in for a state portal, TARA and GovSSO, and a fake clock. Tests only.` For `tara/taratest/doc.go`: `// Package taratest holds fakes of tara.Broker and tara.Client and the conformance suite for service plugins. Tests only.`

**Later note:** this epic is done. `mvp/` was afterwards removed from the tree by the owner's decision; the last commit that contains it is `52c62b3`.

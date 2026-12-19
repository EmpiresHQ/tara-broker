package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The fixtures stand in for real repository files and carry the real module
// path, because that is what scripts/check-imports.sh looks for. The "@M@"
// placeholder keeps that path out of a quoted literal in this file: the script
// reads imports as text, and internal/portalgen may import no package of this
// module, tests included.
func expand(content string) string {
	return strings.ReplaceAll(content, "@M@", modulePath)
}

// write adds one file below dir, creating the parent directories. The content
// must not hold the module path.
func write(t *testing.T, dir, rel, content string) string {
	t.Helper()
	if strings.Contains(content, modulePath) {
		t.Fatalf("fixture %s: the module path must be written as @M@", rel)
	}
	return writeExpanded(t, dir, rel, content)
}

// writeExpanded adds one file below dir, replacing every "@M@" with the module
// path before writing.
func writeExpanded(t *testing.T, dir, rel, content string) string {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(path, []byte(expand(content)), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
	return path
}

// read returns the content of one file below dir; the test fails when missing.
func read(t *testing.T, dir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

// portalSource is the production source of a fixture portal that registers
// itself: an unconditional portal.go with one Plugin function. The fixture
// tree is never compiled, but the file is written the way a real portal writes
// it, and it passes the provider and portal AST lint.
func portalSource(pkg string) string {
	return `package ` + pkg + `

import (
	"context"
	"time"

	"@M@/service"
	"@M@/tara"
)

// Plugin registers the portal.
func Plugin() service.Plugin { return stub{} }

type stub struct{}

func (stub) Name() string                       { return "` + pkg + `" }
func (stub) Title() string                      { return "` + pkg + `" }
func (stub) Origin() string                     { return "https://example.invalid" }
func (stub) Endpoints() []tara.Endpoint         { return nil }
func (stub) Tools() []service.Tool              { return nil }
func (stub) Manifest() service.Manifest         { return service.Manifest{} }
func (stub) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, nil
}
func (stub) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}
`
}

// kitTestSource is a minimal runnable kit test of a fixture portal. The real
// portals drive taratest.CheckProvider and CheckPortal; the fixture calls the
// same kit function, unconditionally, so it satisfies the contributor check.
func kitTestSource(pkg, name string) string {
	call := "taratest.CheckProvider(t)"
	if name == "TestPortalLifecycle" {
		call = "taratest.CheckPortal(t)"
	}
	return "package " + pkg + "\n\nimport (\n\t\"testing\"\n\n\t\"@M@/tara/taratest\"\n)\n\nfunc " + name + "(t *testing.T) { " + call + " }\n"
}

// writePortal adds a package below dir that registers itself: an unconditional
// portal.go with one Plugin function and the two kit test files.
func writePortal(t *testing.T, dir, rel, pkg string) string {
	t.Helper()
	path := writeExpanded(t, dir, rel+"/portal.go", portalSource(pkg))
	writeExpanded(t, dir, rel+"/conformance_test.go", kitTestSource(pkg, "TestConformance"))
	writeExpanded(t, dir, rel+"/integration_test.go", kitTestSource(pkg, "TestPortalLifecycle"))
	return path
}

// writeRaw adds one file below dir with its content untouched: no placeholder
// is expanded, which is how the real copy of scripts/check-imports.sh gets in.
func writeRaw(t *testing.T, dir, rel, content string) string {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", rel, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
	return path
}

// repoScript returns the repository's own scripts/check-imports.sh, the file
// the fixture run below must be the same program.
func repoScript(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "scripts", "check-imports.sh"))
	if err != nil {
		t.Fatalf("read scripts/check-imports.sh: %v", err)
	}
	return string(data)
}

// TestRunRejectsBadArguments checks that the command line is validated before
// the file system is touched: a missing, unknown or extra word and an unknown
// flag must all fail, and no catalog may appear.
func TestRunRejectsBadArguments(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no command", nil, usage},
		{"unknown command", []string{"build"}, usage},
		{"stray argument", []string{"generate", "extra"}, "unexpected argument"},
		{"unknown flag", []string{"generate", "-nope"}, "flag"},
	}
	for _, tc := range cases {
		var out bytes.Buffer
		err := run(tc.args, dir, &out)
		if err == nil {
			t.Errorf("%s: run(%q) returned no error", tc.name, strings.Join(tc.args, " "))
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: run(%q) error = %q, want it to contain %q",
				tc.name, strings.Join(tc.args, " "), err, tc.want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "catalog")); !os.IsNotExist(err) {
		t.Errorf("catalog/ exists after a rejected command line: %v", err)
	}
}

// TestCheckImportsNestedPortal is the fixture for the two rules E18-T5 applies
// to scripts/check-imports.sh: the portal rows of contracts section 1 are
// recursive, and the unquoted allowed list must not be glob-expanded, so a
// generated catalog may import a nested portal such as
// services/health/providers/x.
func TestCheckImportsNestedPortal(t *testing.T) {
	repo := t.TempDir()
	write(t, repo, "go.mod", "module @M@\n\ngo 1.26.0\n")
	writeRaw(t, repo, "scripts/check-imports.sh", repoScript(t))
	writePortal(t, repo, "services/health", "health")
	writePortal(t, repo, "services/health/providers/x", "x")
	writeExpanded(t, repo, "services/health/providers/x/helper.go", `package x

import (
	"fmt"

	"@M@/tara"
)

func why(err error) string { return fmt.Sprint(tara.CodeOf(err)) }
`)
	// One hand-written catalog file that stays inside its own row.
	writeExpanded(t, repo, "catalog/catalog.go", `package catalog

import (
	"@M@/service"
)

func Providers() []service.Provider { return nil }
`)
	// The fixtures a portal package may carry: scripts under a testdata
	// directory are not a package and are never checked, and a test file may
	// use the test harness like contracts section 1 says.
	writeExpanded(t, repo, "services/health/testdata/nested/fixture.go", `package nested

import (
	_ "@M@/daemon"
)
`)
	writeExpanded(t, repo, "services/health/providers/x/wc_test.go", `package x

import (
	"testing"

	"@M@/testutil/writecheck"
)

func TestWrite(t *testing.T) { _ = writecheck.Case{} }
`)
	if err := run([]string{"generate"}, repo, new(bytes.Buffer)); err != nil {
		t.Fatalf("generate: %v", err)
	}
	gen := read(t, repo, generatedFile)
	if !strings.Contains(gen, modulePath+"/services/health/providers/x") {
		t.Fatalf("the generated catalog lost the nested portal:\n%s", gen)
	}

	// 1. A generated catalog that imports a nested portal passes the check.
	// Without set -f the allowed entry "services/*" is replaced here by the
	// directories that exist, so the nested import is refused.
	out := runCheckImports(t, repo)
	if out != "check-imports: ok\n" {
		t.Errorf("check-imports on a catalog with a nested portal = %q, want it to pass", out)
	}

	// 2. The row reaches the nested package itself: it is a portal too, and a
	// sibling portal is not one of its allowed imports.
	writePortal(t, repo, "services/other", "other")
	writeExpanded(t, repo, "services/health/providers/x/sibling.go", `package x

import (
	_ "@M@/services/other"
)
`)
	out = runCheckImports(t, repo)
	if !strings.Contains(out, "services/health/providers/x/sibling.go") ||
		!strings.Contains(out, "may not import services/other") {
		t.Errorf("the recursive row did not refuse the sibling import,\ngot:\n%s", out)
	}
	if err := os.Remove(filepath.Join(repo, "services/health/providers/x/sibling.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(repo, "services/other")); err != nil {
		t.Fatal(err)
	}

	// 3. A directory that is only named like a fixture folder — testdataapi, not
	// testdata — is a production package and the recursive row must reach it.
	writeExpanded(t, repo, "services/health/testdataapi/service.go", `package testdataapi

import (
	_ "@M@/daemon"
)
`)
	out = runCheckImports(t, repo)
	if !strings.Contains(out, "services/health/testdataapi/service.go") ||
		!strings.Contains(out, "may not import daemon") {
		t.Errorf("a production directory named testdata* was skipped,\ngot:\n%s", out)
	}
	if err := os.RemoveAll(filepath.Join(repo, "services", "health", "testdataapi")); err != nil {
		t.Fatal(err)
	}

	// 4. The generated file is not a free pass: an import outside its row is
	// still refused, so rule 1 above cannot pass by accident.
	writeRaw(t, repo, generatedFile, gen+"\nimport _ \""+modulePath+"/store\"\n")
	out = runCheckImports(t, repo)
	if want := generatedFile + ": catalog/ may not import store"; !strings.Contains(out, want) {
		t.Errorf("an illegal import in the generated file was not caught,\nwant %q\ngot:\n%s", want, out)
	}
}

// runCheckImports runs the copy of scripts/check-imports.sh inside the fixture
// tree. The script works from the repository it lives in, so the fixture is a
// repository. The whole output is returned; a non-zero exit is reported with
// it, because the complaints are the point.
func runCheckImports(t *testing.T, repo string) string {
	t.Helper()
	cmd := exec.Command("sh", filepath.Join(repo, "scripts", "check-imports.sh"))
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	text := out.String()
	if err != nil && text == "" {
		t.Fatalf("check-imports.sh did not run: %v", err)
	}
	return text
}

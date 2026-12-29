package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// lintRepo runs the AST lint over a fixture tree after the same scan the
// generator uses.
func lintRepo(t *testing.T, root string) error {
	t.Helper()
	portals, err := scan(root, false)
	if err != nil {
		t.Fatalf("scan fixture: %v", err)
	}
	return lintTree(root, portals)
}

// TestAliasedHTTPRejected covers the net/http selector allowlist of contracts
// section 1: Header, Status* and Method* pass, an aliased import does not hide
// a forbidden selector, and dot or blank imports are refused.
func TestAliasedHTTPRejected(t *testing.T) {
	t.Run("allowed selectors pass", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/selectors.go", `package health

import "net/http"

func accept() http.Header { return http.Header{"Accept": []string{"application/json"}} }

func status(code int) bool { return code == http.StatusOK || code == http.StatusNotFound }

func method() string { return http.MethodGet }
`)
		if err := lintRepo(t, root); err != nil {
			t.Errorf("allowed net/http selectors were refused: %v", err)
		}
	})

	t.Run("aliased allowed selector passes", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/alias.go", `package health

import h "net/http"

func accept() h.Header { return h.Header{} }
`)
		if err := lintRepo(t, root); err != nil {
			t.Errorf("an aliased allowed net/http selector was refused: %v", err)
		}
	})

	t.Run("aliased import indirect selector", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/client.go", `package health

import h "net/http"

func client() *h.Client { return &h.Client{} }
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a net/http Client selector behind an import alias")
		}
		for _, want := range []string{"services/health/client.go", "h.Client", "not allowed"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("dot import", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/dot.go", `package health

import . "net/http"

var ok = StatusOK
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a dot import of net/http")
		}
		for _, want := range []string{"services/health/dot.go", "dot import", "net/http"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("blank import", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/blank.go", `package health

import _ "net/http"

func nothing() {}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a blank import of net/http")
		}
		for _, want := range []string{"services/health/blank.go", "blank import", "net/http"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})
}

// TestHTMLImportAllowedNarrowly covers the one third-party package a portal
// production file may import: the exact golang.org/x/net/html package, and
// never a subpackage, another x/net package or a provider file.
func TestHTMLImportAllowedNarrowly(t *testing.T) {
	t.Run("exact package in portal source passes", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/page.go", `package health

import "golang.org/x/net/html"

func parsePage(body string) error {
	_, err := html.Parse(reader(body))
	return err
}
`)
		if err := lintRepo(t, root); err != nil {
			t.Errorf("the reviewed HTML parser import was refused: %v", err)
		}
	})

	t.Run("subpackage in portal source is refused", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/page.go", `package health

import "golang.org/x/net/html/atom"

func kind() atom.Atom { return atom.P }
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a golang.org/x/net subpackage")
		}
		for _, want := range []string{"services/health/page.go", "golang.org/x/net/html/atom", "not allowed"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("other third-party package is refused", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/page.go", `package health

import "golang.org/x/net/proxy"

func dialer() interface{} { return proxy.Direct }
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted another golang.org/x/net package")
		}
		if !strings.Contains(err.Error(), "golang.org/x/net/proxy") ||
			!strings.Contains(err.Error(), "not allowed") {
			t.Errorf("lint error %q does not name the refused package", err)
		}
	})

	t.Run("provider source is refused", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeProviderFixture(t, root, "providers/govsso", "govsso")
		writeExpanded(t, root, "providers/govsso/page.go", `package govsso

import "golang.org/x/net/html"

func parsePage(body string) error {
	_, err := html.Parse(reader(body))
	return err
}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted the HTML parser import in provider source")
		}
		for _, want := range []string{"providers/govsso/page.go", "golang.org/x/net/html", "not allowed"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})
}

// TestNestedPackageCannotEscape covers the build-tag and nesting rules: a
// forbidden import or construct in a nested provider or plugin package behind a
// build constraint is still found, a build-tagged kit test is not runnable, and
// a test-only fixture package is scoped to itself.
func TestNestedPackageCannotEscape(t *testing.T) {
	t.Run("nested plugin file behind build tag", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writePortal(t, root, "services/health/providers/nested", "nested")
		writeExpanded(t, root, "services/health/providers/nested/leak.go", `//go:build linux

package nested

import "os"

func host() string { return os.Getenv("TARA_SECRET") }
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint missed a forbidden import in a build-tagged nested plugin file")
		}
		for _, want := range []string{"services/health/providers/nested/leak.go", `"os"`, "not allowed"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("nested provider file behind build tag", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "providers/govsso/internal/leak/leak.go", `//go:build linux

package leak

import "unsafe"

func size() uintptr { return unsafe.Sizeof(0) }
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint missed a forbidden import in a build-tagged nested provider file")
		}
		for _, want := range []string{"providers/govsso/internal/leak/leak.go", `"unsafe"`, "not allowed"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("build-tagged kit test is not runnable", func(t *testing.T) {
		root := fixture(t)
		writeExpanded(t, root, "services/health/portal.go", portalSource("health"))
		writeExpanded(t, root, "services/health/conformance_test.go",
			"//go:build linux\n\n"+kitTestSource("health", "TestConformance"))
		writeExpanded(t, root, "services/health/integration_test.go",
			kitTestSource("health", "TestPortalLifecycle"))
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a build-tagged TestConformance as runnable")
		}
		for _, want := range []string{"services/health", "TestConformance", "build constraint"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("test-only fixture package stays in its own package", func(t *testing.T) {
		root := fixture(t)
		writeExpanded(t, root, "services/health/portal.go", portalSource("health"))
		// A nested package with tests only: it is not a production package, its
		// test-side imports are not linted as production source, and its tests
		// do not satisfy the kit requirement of services/health.
		writeExpanded(t, root, "services/health/nested/kit_test.go", `package nested

import (
	"os"
	"testing"
)

func TestConformance(t *testing.T) { _ = os.Getenv("X") }

func TestPortalLifecycle(t *testing.T) {}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a plugin whose only kit tests live in a nested package")
		}
		if strings.Contains(err.Error(), "services/health/nested/kit_test.go") {
			t.Errorf("lint treated a test-only fixture package as production source: %v", err)
		}
		for _, want := range []string{
			"services/health: missing TestConformance",
			"services/health: missing TestPortalLifecycle",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})
}

// testEventLine renders one go test -json event line.
func testEventLine(t *testing.T, action, pkg, name string) string {
	t.Helper()
	data, err := json.Marshal(map[string]string{"Action": action, "Package": pkg, "Test": name})
	if err != nil {
		t.Fatalf("marshal test event: %v", err)
	}
	return string(data) + "\n"
}

// kitSubtestNames returns the fixed kit subtests of one top-level kit test
// that every active portal must have run.
func kitSubtestNames(top string) []string {
	if top == "TestConformance" {
		return []string{
			"declarations",
			"tools/names",
			"tools/stored",
			"stateless",
			"service/liveness",
			"service/complete-login",
		}
	}
	return []string{
		"setup",
		"login",
		"call",
		"wrong-subject",
		"maintenance",
		"recovery",
		"expiry",
		"revocation",
		"disable",
	}
}

// passingKitStream renders a complete passing go test -json stream for one
// package: both top-level kit tests and every fixed kit subtest.
func passingKitStream(t *testing.T, pkg string) string {
	t.Helper()
	var b strings.Builder
	for _, top := range []string{"TestConformance", "TestPortalLifecycle"} {
		for _, action := range []string{"run", "pass"} {
			b.WriteString(testEventLine(t, action, pkg, top))
			for _, sub := range kitSubtestNames(top) {
				b.WriteString(testEventLine(t, action, pkg, top+"/"+sub))
			}
		}
	}
	return b.String()
}

// TestSkippedKitFails distinguishes a passing kit result from a skipped, failed
// or absent one, checks package scoping, and checks that an incomplete pending
// package is permitted only in development.
func TestSkippedKitFails(t *testing.T) {
	const pkgHealth = modulePath + "/services/health"
	const pkgOther = modulePath + "/services/other"
	portals := []portal{{rel: "services/health", name: "health"}}

	t.Run("pass", func(t *testing.T) {
		stream := passingKitStream(t, pkgHealth)
		if err := checkKitResults(portals, strings.NewReader(stream)); err != nil {
			t.Errorf("a passing kit result was refused: %v", err)
		}
	})

	t.Run("early return before kit call", func(t *testing.T) {
		// The top-level test passes because it returned early; no kit subtest
		// ran. The lifecycle stream is complete, the conformance one has only
		// the top-level pass.
		stream := testEventLine(t, "run", pkgHealth, "TestConformance") +
			testEventLine(t, "pass", pkgHealth, "TestConformance")
		for _, top := range []string{"TestPortalLifecycle"} {
			for _, action := range []string{"run", "pass"} {
				stream += testEventLine(t, action, pkgHealth, top)
				for _, sub := range kitSubtestNames(top) {
					stream += testEventLine(t, action, pkgHealth, top+"/"+sub)
				}
			}
		}
		err := checkKitResults(portals, strings.NewReader(stream))
		if err == nil {
			t.Fatal("a top-level pass with no conformance kit subtests was accepted")
		}
		if want := "services/health: TestConformance/declarations has no result in go test -json output"; !strings.Contains(err.Error(), want) {
			t.Errorf("kit error %q does not contain %q", err, want)
		}
	})

	t.Run("skipped kit subtest", func(t *testing.T) {
		var stream strings.Builder
		for _, top := range []string{"TestConformance", "TestPortalLifecycle"} {
			for _, action := range []string{"run", "pass"} {
				stream.WriteString(testEventLine(t, action, pkgHealth, top))
				for _, sub := range kitSubtestNames(top) {
					name := top + "/" + sub
					event := action
					if name == "TestConformance/stateless" && action == "pass" {
						event = "skip"
					}
					stream.WriteString(testEventLine(t, event, pkgHealth, name))
				}
			}
		}
		err := checkKitResults(portals, strings.NewReader(stream.String()))
		if err == nil {
			t.Fatal("a skipped kit subtest was accepted under a passing top-level test")
		}
		if want := "services/health: TestConformance/stateless was skipped"; !strings.Contains(err.Error(), want) {
			t.Errorf("kit error %q does not contain %q", err, want)
		}
	})

	t.Run("skipped", func(t *testing.T) {
		stream := testEventLine(t, "run", pkgHealth, "TestConformance") +
			testEventLine(t, "skip", pkgHealth, "TestConformance") +
			testEventLine(t, "pass", pkgHealth, "TestPortalLifecycle")
		err := checkKitResults(portals, strings.NewReader(stream))
		if err == nil {
			t.Fatal("a skipped TestConformance was accepted")
		}
		if want := "services/health: TestConformance was skipped"; !strings.Contains(err.Error(), want) {
			t.Errorf("kit error %q does not contain %q", err, want)
		}
	})

	t.Run("failed", func(t *testing.T) {
		stream := testEventLine(t, "fail", pkgHealth, "TestConformance") +
			testEventLine(t, "pass", pkgHealth, "TestPortalLifecycle")
		err := checkKitResults(portals, strings.NewReader(stream))
		if err == nil {
			t.Fatal("a failed TestConformance was accepted")
		}
		if want := "services/health: TestConformance failed"; !strings.Contains(err.Error(), want) {
			t.Errorf("kit error %q does not contain %q", err, want)
		}
	})

	t.Run("absent and other package", func(t *testing.T) {
		stream := testEventLine(t, "pass", pkgHealth, "TestConformance") +
			testEventLine(t, "run", pkgOther, "TestPortalLifecycle") +
			testEventLine(t, "pass", pkgOther, "TestPortalLifecycle")
		err := checkKitResults(portals, strings.NewReader(stream))
		if err == nil {
			t.Fatal("an absent TestPortalLifecycle was accepted because another package has one")
		}
		if want := "services/health: TestPortalLifecycle has no result in go test -json output"; !strings.Contains(err.Error(), want) {
			t.Errorf("kit error %q does not contain %q", err, want)
		}
		if strings.Contains(err.Error(), "services/other") {
			t.Errorf("kit error %q named the unrelated package", err)
		}
	})

	t.Run("skipped after pass", func(t *testing.T) {
		stream := testEventLine(t, "run", pkgHealth, "TestConformance") +
			testEventLine(t, "pass", pkgHealth, "TestConformance") +
			testEventLine(t, "run", pkgHealth, "TestConformance") +
			testEventLine(t, "skip", pkgHealth, "TestConformance") +
			testEventLine(t, "run", pkgHealth, "TestPortalLifecycle") +
			testEventLine(t, "pass", pkgHealth, "TestPortalLifecycle")
		err := checkKitResults(portals, strings.NewReader(stream))
		if err == nil {
			t.Fatal("a skip after a pass was accepted")
		}
		if want := "services/health: TestConformance was skipped"; !strings.Contains(err.Error(), want) {
			t.Errorf("kit error %q does not contain %q", err, want)
		}
		stream = testEventLine(t, "skip", pkgHealth, "TestConformance") +
			testEventLine(t, "pass", pkgHealth, "TestConformance") +
			testEventLine(t, "pass", pkgHealth, "TestPortalLifecycle")
		err = checkKitResults(portals, strings.NewReader(stream))
		if err == nil {
			t.Fatal("a pass after a skip hid the skip")
		}
		if want := "services/health: TestConformance was skipped"; !strings.Contains(err.Error(), want) {
			t.Errorf("kit error %q does not contain %q", err, want)
		}
	})

	t.Run("malformed line keeps its content out of the error", func(t *testing.T) {
		err := checkKitResults(portals, strings.NewReader("not json SECRET-MARKER\n"))
		if err == nil {
			t.Fatal("malformed go test -json output was accepted")
		}
		if !strings.Contains(err.Error(), "unreadable go test -json output") {
			t.Errorf("kit error %q does not say the stream was unreadable", err)
		}
		if strings.Contains(err.Error(), "SECRET-MARKER") {
			t.Errorf("kit error repeats the unreadable line: %v", err)
		}
	})

	t.Run("command and pending development", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		if err := run([]string{"generate"}, root, new(bytes.Buffer)); err != nil {
			t.Fatalf("generate: %v", err)
		}
		results := writeKitResults(t, []string{"services/health"})

		var out bytes.Buffer
		if err := run([]string{"check", "-tests", results}, root, &out); err != nil {
			t.Fatalf("check on an up-to-date, passing tree: %v", err)
		}
		if got := out.String(); got != "portalgen check: ok (1 portals)\n" {
			t.Errorf("check output = %q", got)
		}

		// Release refuses a run without the go test -json evidence at all.
		if err := run([]string{"check", "-release"}, root, new(bytes.Buffer)); err == nil ||
			!strings.Contains(err.Error(), "-tests") {
			t.Errorf("check -release without -tests = %v, want it to demand -tests", err)
		}

		// A pending scaffold is incomplete work in progress: development permits
		// it, release refuses it.
		write(t, root, "services/health/providers/wip/portal.pending", "pending\n")
		writeExpanded(t, root, "services/health/providers/wip/service.go", `package wip

import "@M@/tara"

func Margin() string { return tara.RefreshMargin.String() }
`)
		out.Reset()
		if err := run([]string{"check", "-tests", results}, root, &out); err != nil {
			t.Errorf("development check refused an incomplete pending package: %v", err)
		}
		err := run([]string{"check", "-release", "-tests", results}, root, new(bytes.Buffer))
		if err == nil {
			t.Fatal("release check accepted an incomplete pending package")
		}
		for _, want := range []string{"services/health/providers/wip", "portal.pending"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("release error %q does not contain %q", err, want)
			}
		}

		// Stale catalog is part of the same contributor check.
		writePortal(t, root, "services/health/providers/late", "late")
		err = run([]string{"check", "-tests", results}, root, new(bytes.Buffer))
		if err == nil || !strings.Contains(err.Error(), generatedFile) ||
			!strings.Contains(err.Error(), "stale") {
			t.Errorf("check on a stale catalog = %v, want it to name %s as stale", err, generatedFile)
		}
	})
}

// writeKitResults writes a passing go test -json stream for the given portal
// package directories and returns the file path.
func writeKitResults(t *testing.T, rels []string) string {
	t.Helper()
	var b strings.Builder
	for _, rel := range rels {
		b.WriteString(passingKitStream(t, modulePath+"/"+rel))
	}
	path := filepath.Join(t.TempDir(), "test-results.json")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write test results: %v", err)
	}
	return path
}

// snapshotTree maps every file below root to its content.
func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[relOf(root, path)] = string(data)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return files
}

// changedPaths returns the sorted paths whose content differs between two
// snapshots, including added and removed files.
func changedPaths(before, after map[string]string) []string {
	seen := make(map[string]bool, len(before)+len(after))
	for path := range before {
		seen[path] = true
	}
	for path := range after {
		seen[path] = true
	}
	var out []string
	for path := range seen {
		if before[path] != after[path] {
			out = append(out, path)
		}
	}
	sort.Strings(out)
	return out
}

// portalWithProviderSource is a fixture portal that imports one provider
// package, so the second provider is shared across two plugins.
func portalWithProviderSource(pkg, provRel, provPkg string) string {
	return `package ` + pkg + `

import (
	"context"
	"time"

	"@M@/` + provRel + `"
	"@M@/service"
	"@M@/tara"
)

const _ = ` + provPkg + `.ID

// Plugin registers the portal.
func Plugin() service.Plugin { return stub{} }

type stub struct{}

func (stub) Name() string               { return "` + pkg + `" }
func (stub) Title() string              { return "` + pkg + `" }
func (stub) Origin() string             { return "https://example.invalid" }
func (stub) Endpoints() []tara.Endpoint { return nil }
func (stub) Tools() []service.Tool      { return nil }
func (stub) Manifest() service.Manifest { return service.Manifest{} }
func (stub) CompleteLogin(context.Context, tara.Client) (tara.Actor, time.Time, error) {
	return tara.Actor{}, time.Time{}, nil
}
func (stub) Liveness(context.Context, tara.Client) (time.Time, error) {
	return time.Time{}, nil
}
`
}

// writeProviderFixture adds one synthetic provider package.
func writeProviderFixture(t *testing.T, root, rel, pkg string) {
	t.Helper()
	write(t, root, rel+"/provider.go", "package "+pkg+"\n\n// ID is the synthetic provider identifier.\nconst ID = \""+pkg+"\"\n")
}

// writePortalWithProvider adds a fixture portal that imports provRel, plus its
// two kit test files.
func writePortalWithProvider(t *testing.T, root, rel, pkg, provRel, provPkg string) {
	t.Helper()
	writeExpanded(t, root, rel+"/portal.go", portalWithProviderSource(pkg, provRel, provPkg))
	writeExpanded(t, root, rel+"/conformance_test.go", kitTestSource(pkg, "TestConformance"))
	writeExpanded(t, root, rel+"/integration_test.go", kitTestSource(pkg, "TestPortalLifecycle"))
}

// TestFourthPortalDiff adds a synthetic fourth plugin that shares a second
// provider with an existing plugin, and checks that only its folder and the
// generated catalog change, that a stale catalog is refused, and that the whole
// contributor gate passes.
func TestFourthPortalDiff(t *testing.T) {
	root := fixture(t)
	writeRaw(t, root, "scripts/check-imports.sh", repoScript(t))
	writeProviderFixture(t, root, "providers/govsso", "govsso")
	writeProviderFixture(t, root, "providers/direct", "direct")

	writePortalWithProvider(t, root, "services/health", "health", "providers/govsso", "govsso")
	writePortalWithProvider(t, root, "services/eesti", "eesti", "providers/govsso", "govsso")
	writePortalWithProvider(t, root, "services/fines", "fines", "providers/direct", "direct")
	if err := run([]string{"generate"}, root, new(bytes.Buffer)); err != nil {
		t.Fatalf("baseline generate: %v", err)
	}
	if err := lintRepo(t, root); err != nil {
		t.Fatalf("baseline lint: %v", err)
	}
	before := snapshotTree(t, root)

	// The fourth plugin shares the second provider with services/fines.
	writePortalWithProvider(t, root, "services/health/providers/example", "example", "providers/direct", "direct")

	// The stale catalog is refused before anything is regenerated.
	err := run([]string{"check", "-tests", writeKitResults(t, []string{
		"services/health", "services/eesti", "services/fines", "services/health/providers/example",
	})}, root, new(bytes.Buffer))
	if err == nil {
		t.Fatal("check accepted a stale catalog after a fourth plugin was added")
	}
	if want := generatedFile + " is stale: run go run ./internal/portalgen generate"; err.Error() != want {
		t.Errorf("stale check error = %q, want %q", err, want)
	}
	if got := changedPaths(before, snapshotTree(t, root)); strings.Join(got, ",") !=
		"services/health/providers/example/conformance_test.go,"+
			"services/health/providers/example/integration_test.go,"+
			"services/health/providers/example/portal.go" {
		t.Errorf("a failed check changed files: %v", got)
	}

	var out bytes.Buffer
	if err := run([]string{"generate"}, root, &out); err != nil {
		t.Fatalf("generate with the fourth plugin: %v", err)
	}
	if got := out.String(); got != "wrote catalog/providers_gen.go (4 portals)\n" {
		t.Errorf("generate output = %q", got)
	}
	after := snapshotTree(t, root)
	wantChanged := []string{
		generatedFile,
		"services/health/providers/example/conformance_test.go",
		"services/health/providers/example/integration_test.go",
		"services/health/providers/example/portal.go",
	}
	if got := changedPaths(before, after); strings.Join(got, ",") != strings.Join(wantChanged, ",") {
		t.Errorf("adding a fourth plugin changed %v, want only %v", got, wantChanged)
	}
	gen := read(t, root, generatedFile)
	if !strings.Contains(gen, `p0 "`+modulePath+`/services/eesti"`) ||
		!strings.Contains(gen, `p1 "`+modulePath+`/services/fines"`) ||
		!strings.Contains(gen, `p2 "`+modulePath+`/services/health"`) ||
		!strings.Contains(gen, `p3 "`+modulePath+`/services/health/providers/example"`) {
		t.Errorf("the generated catalog does not order the four portals by import path:\n%s", gen)
	}

	// The whole contributor gate passes on the resulting tree.
	results := writeKitResults(t, []string{
		"services/health", "services/eesti", "services/fines", "services/health/providers/example",
	})
	out.Reset()
	if err := run([]string{"check", "-tests", results}, root, &out); err != nil {
		t.Fatalf("check after the fourth plugin: %v", err)
	}
	if got := out.String(); got != "portalgen check: ok (4 portals)\n" {
		t.Errorf("check output = %q", got)
	}
	out.Reset()
	if err := run([]string{"check", "-release", "-tests", results}, root, &out); err != nil {
		t.Fatalf("release check after the fourth plugin: %v", err)
	}
	if got := out.String(); got != "portalgen check: ok (4 portals)\n" {
		t.Errorf("release check output = %q", got)
	}
	if got := runCheckImports(t, root); got != "check-imports: ok\n" {
		t.Errorf("check-imports on the fourth-plugin tree = %q, want it to pass", got)
	}
}

// TestKitTestsMustInvokeKits requires the two kit tests to actually call the
// conformance and lifecycle kits, not just exist with an empty body.
func TestKitTestsMustInvokeKits(t *testing.T) {
	t.Run("empty bodies", func(t *testing.T) {
		root := fixture(t)
		writeExpanded(t, root, "services/health/portal.go", portalSource("health"))
		writeExpanded(t, root, "services/health/conformance_test.go",
			"package health\n\nimport \"testing\"\n\nfunc TestConformance(t *testing.T) {}\n")
		writeExpanded(t, root, "services/health/integration_test.go",
			"package health\n\nimport \"testing\"\n\nfunc TestPortalLifecycle(t *testing.T) {}\n")
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted empty kit tests")
		}
		for _, want := range []string{
			"services/health: TestConformance does not call taratest.CheckProvider",
			"services/health: TestPortalLifecycle does not call taratest.CheckPortal",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("swapped kit calls", func(t *testing.T) {
		root := fixture(t)
		writeExpanded(t, root, "services/health/portal.go", portalSource("health"))
		writeExpanded(t, root, "services/health/conformance_test.go",
			"package health\n\nimport (\n\t\"testing\"\n\n\t\"@M@/tara/taratest\"\n)\n\nfunc TestConformance(t *testing.T) { taratest.CheckPortal(t) }\n")
		writeExpanded(t, root, "services/health/integration_test.go",
			"package health\n\nimport (\n\t\"testing\"\n\n\t\"@M@/tara/taratest\"\n)\n\nfunc TestPortalLifecycle(t *testing.T) { taratest.CheckProvider(t) }\n")
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted swapped kit calls")
		}
		for _, want := range []string{
			"services/health: TestConformance does not call taratest.CheckProvider",
			"services/health: TestPortalLifecycle does not call taratest.CheckPortal",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("aliased taratest import passes", func(t *testing.T) {
		root := fixture(t)
		writeExpanded(t, root, "services/health/portal.go", portalSource("health"))
		writeExpanded(t, root, "services/health/conformance_test.go",
			"package health\n\nimport (\n\t\"testing\"\n\n\ttt \"@M@/tara/taratest\"\n)\n\nfunc TestConformance(t *testing.T) { tt.CheckProvider(t) }\n")
		writeExpanded(t, root, "services/health/integration_test.go",
			"package health\n\nimport (\n\t\"testing\"\n\n\ttt \"@M@/tara/taratest\"\n)\n\nfunc TestPortalLifecycle(t *testing.T) { tt.CheckPortal(t) }\n")
		if err := lintRepo(t, root); err != nil {
			t.Errorf("lint refused kit calls through an import alias: %v", err)
		}
	})
}

// TestForbiddenWaitsAndLogging covers the remaining real-time waits and direct
// logging calls, including aliased imports and the print builtins.
func TestForbiddenWaitsAndLogging(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want []string
	}{
		{"aliased time.NewTicker", `package health

import t "time"

func tick() { _ = t.NewTicker(t.Second) }
`,
			[]string{"services/health/extra.go", "time.NewTicker", "not allowed"}},
		{"time.AfterFunc", `package health

import "time"

func later(f func()) { time.AfterFunc(time.Second, f) }
`,
			[]string{"services/health/extra.go", "time.AfterFunc", "not allowed"}},
		{"aliased context.AfterFunc", `package health

import ctxpkg "context"

func later(f func()) { _ = ctxpkg.AfterFunc(ctxpkg.Background(), f) }
`,
			[]string{"services/health/extra.go", "context.AfterFunc", "not allowed"}},
		{"fmt.Println", `package health

import "fmt"

func say() { fmt.Println("hi") }
`,
			[]string{"services/health/extra.go", "fmt.Println", "not allowed"}},
		{"aliased fmt.Printf", `package health

import out "fmt"

func say() { out.Printf("hi") }
`,
			[]string{"services/health/extra.go", "fmt.Printf", "not allowed"}},
		{"fmt.Print", `package health

import "fmt"

func say() { fmt.Print("hi") }
`,
			[]string{"services/health/extra.go", "fmt.Print", "not allowed"}},
		{"builtin println", `package health

func say() { println("hi") }
`,
			[]string{"services/health/extra.go", "built-in println", "not allowed"}},
		{"builtin print", `package health

func say() { print("hi") }
`,
			[]string{"services/health/extra.go", "built-in print", "not allowed"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			writePortal(t, root, "services/health", "health")
			writeExpanded(t, root, "services/health/extra.go", tc.src)
			err := lintRepo(t, root)
			if err == nil {
				t.Fatalf("lint accepted %s", tc.name)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("lint error %q does not contain %q", err, want)
				}
			}
		})
	}

	t.Run("allowed formatting and context pass", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/extra.go", `package health

import (
	"context"
	"fmt"
	"time"
)

func run(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if ctx.Err() != nil {
		return "", fmt.Errorf("stopped: %w", ctx.Err())
	}
	return fmt.Sprintf("%s", time.UTC), nil
}
`)
		if err := lintRepo(t, root); err != nil {
			t.Errorf("allowed context and formatting were refused: %v", err)
		}
	})
}

// TestMutationsResolvedByScope checks lexical shadowing, package-backed local
// aliases and mutating helper calls such as maps.Copy.
func TestMutationsResolvedByScope(t *testing.T) {
	t.Run("nested shadowing leaves outer mutation visible", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/mutate.go", `package health

var cache = map[string]int{}

func touch() {
	{
		cache := map[string]int{}
		cache["inner"] = 1
	}
	cache["outer"] = 2
}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint missed the mutation of the package-level map after a nested shadow")
		}
		want := `package-level var "cache" is mutated`
		if got := strings.Count(err.Error(), want); got != 1 {
			t.Errorf("mutation findings for cache = %d, want 1: %v", got, err)
		}
	})

	t.Run("mutation through local map alias", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/mutate.go", `package health

var cache = map[string]int{}

func touch() {
	m := cache
	m["k"] = 1
}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint missed a write through a local alias of a package-level map")
		}
		if want := `package-level var "cache" is mutated`; !strings.Contains(err.Error(), want) {
			t.Errorf("lint error %q does not contain %q", err, want)
		}
	})

	t.Run("maps.Copy through alias import", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/mutate.go", `package health

import m "maps"

var cache = map[string]int{}

func touch() {
	m.Copy(cache, map[string]int{"a": 1})
}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint missed maps.Copy into a package-level map")
		}
		if want := `package-level var "cache" is mutated`; !strings.Contains(err.Error(), want) {
			t.Errorf("lint error %q does not contain %q", err, want)
		}
	})

	t.Run("generic maps.Copy instantiation", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/mutate.go", `package health

import "maps"

var cache = map[string]int{}

func touch(values map[string]int) {
	maps.Copy[map[string]int](cache, values)
}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint missed a generic maps.Copy instantiation into a package-level map")
		}
		if want := `package-level var "cache" is mutated`; !strings.Contains(err.Error(), want) {
			t.Errorf("lint error %q does not contain %q", err, want)
		}
	})

	t.Run("maps.Insert mutation", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/mutate.go", `package health

import "maps"

var cache = map[string]int{}

func touch(values map[string]int) {
	maps.Insert(cache, maps.All(values))
}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint missed maps.Insert into a package-level map")
		}
		if want := `package-level var "cache" is mutated`; !strings.Contains(err.Error(), want) {
			t.Errorf("lint error %q does not contain %q", err, want)
		}
	})

	t.Run("mutating methods on shared header and query maps", func(t *testing.T) {
		cases := []struct {
			name string
			src  string
			want string
		}{
			{"header Set", `package health

import "net/http"

var headers = http.Header{}

func setHeader(id string) { headers.Set("X-User", id) }
`, `package-level var "headers" is mutated`},
			{"header Del", `package health

import "net/http"

var headers = http.Header{}

func dropHeader() { headers.Del("X-User") }
`, `package-level var "headers" is mutated`},
			{"values Add", `package health

import "net/url"

var params = url.Values{}

func addParam(id string) { params.Add("id", id) }
`, `package-level var "params" is mutated`},
			{"aliased receiver Set", `package health

import "net/http"

var headers = http.Header{}

func setHeader(id string) {
	h := headers
	h.Set("X-User", id)
}
`, `package-level var "headers" is mutated`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				root := fixture(t)
				writePortal(t, root, "services/health", "health")
				writeExpanded(t, root, "services/health/mutate.go", tc.src)
				err := lintRepo(t, root)
				if err == nil {
					t.Fatalf("lint missed %s on a package-backed map", tc.name)
				}
				if !strings.Contains(err.Error(), tc.want) {
					t.Errorf("lint error %q does not contain %q", err, tc.want)
				}
			})
		}
	})

	t.Run("local header and query maps remain mutable", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/mutate.go", `package health

import (
	"net/http"
	"net/url"
)

func touch() {
	headers := http.Header{}
	headers.Set("X-User", "synthetic")
	headers.Add("X-User", "synthetic")
	headers.Del("X-User")
	params := url.Values{}
	params.Add("id", "synthetic")
	params.Set("id", "synthetic")
	params.Del("id")
}
`)
		if err := lintRepo(t, root); err != nil {
			t.Errorf("mutating methods on local maps were refused: %v", err)
		}
	})

	t.Run("local collections remain mutable", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/mutate.go", `package health

import "maps"

func touch() {
	local := map[string]int{}
	alias := local
	alias["k"] = 1
	maps.Copy(local, map[string]int{"a": 1})
}
`)
		if err := lintRepo(t, root); err != nil {
			t.Errorf("local collection mutations were refused: %v", err)
		}
	})
}

// TestPackageVarInitializersChecked checks blank and composite-literal package
// variables recursively while preserving legitimate interface assertions.
func TestPackageVarInitializersChecked(t *testing.T) {
	t.Run("blank initializer call", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/vars.go", `package health

func register() int { return 1 }

var _ = register()
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a blank package variable initialized by a function call")
		}
		for _, want := range []string{"services/health/vars.go", "not an immutable declaration"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("composite literal element call", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/vars.go", `package health

func register() int { return 1 }

var table = []int{register()}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a composite literal with a function call element")
		}
		for _, want := range []string{"services/health/vars.go", `package-level var "table"`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("blank composite literal element call", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/vars.go", `package health

func register() int { return 1 }

var _ []int = []int{register()}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a blank package variable whose composite literal calls a function")
		}
		for _, want := range []string{"services/health/vars.go", "not an immutable declaration"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("selector receiver call", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/vars.go", `package health

type box struct {
	id int
}

func register() box { return box{} }

var table = []int{register().id}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a selector on a function call in a package variable initializer")
		}
		for _, want := range []string{"services/health/vars.go", `package-level var "table"`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("declarations and interface assertions pass", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/vars.go", `package health

import (
	"errors"
	"regexp"
)

type runner struct{}

func (*runner) Run() {}

var _ interface{ Run() } = (*runner)(nil)
var table = []int{1, 2, 3}
var fixed = errors.New("fixed")
var pattern = regexp.MustCompile("^[a-z]+$")
var errs = []error{errors.New("one")}
`)
		if err := lintRepo(t, root); err != nil {
			t.Errorf("legitimate immutable package declarations were refused: %v", err)
		}
	})
}

// TestPortalTestsImportScoped enforces the package-specific test import
// restrictions of contracts section 1: a portal test may not import a sibling
// portal, and a provider test stays inside its own row and the test exceptions.
func TestPortalTestsImportScoped(t *testing.T) {
	t.Run("portal test importing sibling portal", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/fines", "fines")
		writeExpanded(t, root, "services/fines/eesti_test.go", `package fines

import (
	"testing"

	"@M@/services/eesti"
)

var _ = eesti.Plugin

func TestSibling(t *testing.T) {}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a fees test importing another portal")
		}
		for _, want := range []string{"services/fines/eesti_test.go", "services/eesti", "not allowed"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
		if err := run([]string{"lint", "-release"}, root, new(bytes.Buffer)); err == nil ||
			!strings.Contains(err.Error(), "services/eesti") {
			t.Errorf("release lint accepted a sibling portal import: %v", err)
		}
	})

	t.Run("provider test importing a portal", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "providers/govsso/provider.go", "package govsso\n\nconst ID = \"govsso\"\n")
		writeExpanded(t, root, "providers/govsso/leak_test.go", `package govsso

import (
	"testing"

	"@M@/services/health"
)

var _ = health.Plugin

func TestLeak(t *testing.T) {}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted a provider test importing a portal")
		}
		for _, want := range []string{"providers/govsso/leak_test.go", "services/health", "not allowed"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})

	t.Run("allowed test imports pass", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/helpers_test.go", `package health

import (
	"testing"

	"@M@/authn"
	"@M@/authn/authntest"
	"@M@/providers/govsso"
	"@M@/service"
	"@M@/store"
	"@M@/tara"
	"@M@/tara/taratest"
	"@M@/testutil/fakeportal"
	"@M@/testutil/writecheck"
)

var (
	_ authn.Method
	_ authntest.Runtime
	_ service.Tool
	_ store.Session
	_ tara.Actor
	_ taratest.ToolCase
	_ fakeportal.FakeClock
	_ writecheck.Case
)

func TestHelpers(t *testing.T) {}
`)
		if err := lintRepo(t, root); err != nil {
			t.Errorf("allowed portal test imports were refused: %v", err)
		}
	})
}

// TestXMLImportAllowedNarrowly covers the XML parser import: portal
// production source may use encoding/xml, while provider source may not.
func TestXMLImportAllowedNarrowly(t *testing.T) {
	t.Run("exact package in portal source passes", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeExpanded(t, root, "services/health/nav.go", `package health

import "encoding/xml"

func parseNavigation(body []byte) error {
	var v struct{}
	return xml.Unmarshal(body, &v)
}
`)
		if err := lintRepo(t, root); err != nil {
			t.Errorf("the reviewed XML parser import was refused: %v", err)
		}
	})

	t.Run("provider source is refused", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		writeProviderFixture(t, root, "providers/govsso", "govsso")
		writeExpanded(t, root, "providers/govsso/nav.go", `package govsso

import "encoding/xml"

func parseNavigation(body []byte) error {
	var v struct{}
	return xml.Unmarshal(body, &v)
}
`)
		err := lintRepo(t, root)
		if err == nil {
			t.Fatal("lint accepted encoding/xml in provider source")
		}
		for _, want := range []string{"providers/govsso/nav.go", "encoding/xml", "not allowed"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("lint error %q does not contain %q", err, want)
			}
		}
	})
}

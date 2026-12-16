package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNestedPortal checks that the walk reaches a portal that lives under
// another portal package, and that the noise of a portal tree — testdata, a
// test-only package — is not mistaken for a portal that must register itself.
func TestNestedPortal(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", "module @M@\n\ngo 1.26.0\n")
	writePortal(t, root, "services/health", "health")
	writePortal(t, root, "services/health/providers/x", "x")
	// Not packages to register: fixtures, and a directory with tests only.
	writeExpanded(t, root, "services/health/testdata/portal.go", `package testdata

import (
	_ "@M@/store"
)
`)
	writeExpanded(t, root, "services/health/internal/scratch_test.go", `package internal_test

import (
	"testing"

	_ "@M@/store"
)

func TestScratch(*testing.T) {}
`)

	got, err := scan(root, false)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	want := []portal{
		{rel: "services/health", name: "health"},
		{rel: "services/health/providers/x", name: "x"},
	}
	if len(got) != len(want) {
		t.Fatalf("scan found %d portals %v, want %d %v", len(got), got, len(want), want)
	}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("portal %d = %+v, want %+v", i, got[i], w)
		}
	}
}

// TestNestedPortalOrder checks the order the generated constructors must
// follow: sorted by import path, a nested portal after the package it lives
// under, and independent of the order the tree was written in.
func TestNestedPortalOrder(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", "module @M@\n\ngo 1.26.0\n")
	writePortal(t, root, "services/health/providers/zeta", "zeta")
	writePortal(t, root, "services/health/providers/alpha", "alpha")
	writePortal(t, root, "services/health", "health")
	writePortal(t, root, "services/eesti", "eesti")

	got, err := scan(root, false)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	var rels []string
	for _, p := range got {
		rels = append(rels, p.rel)
	}
	want := "services/eesti services/health services/health/providers/alpha services/health/providers/zeta"
	if strings.Join(rels, " ") != want {
		t.Errorf("scan order = %q, want %q", strings.Join(rels, " "), want)
	}
}

// TestMissingMarker checks that a production package under services/ that
// neither registers itself nor declares itself pending is an error, named by
// its directory, and that nothing is written for it.
func TestMissingMarker(t *testing.T) {
	root := t.TempDir()
	write(t, root, "go.mod", "module @M@\n\ngo 1.26.0\n")
	writePortal(t, root, "services/health", "health")
	writeExpanded(t, root, "services/stray/service.go", `package stray

import (
	"@M@/tara"
)

func Origin() string { return tara.RefreshMargin.String() }
`)

	_, err := scan(root, false)
	if err == nil {
		t.Fatal("scan accepted services/stray with no portal.go and no portal.pending")
	}
	if !strings.Contains(err.Error(), "services/stray") {
		t.Errorf("error %q does not name services/stray", err)
	}
	if !strings.Contains(err.Error(), "portal.go") {
		t.Errorf("error %q does not say what is missing", err)
	}
	// The same package with a Plugin function outside portal.go is still
	// unregistered: the marker is the file, not the idea.
	markerless := t.TempDir()
	write(t, markerless, "go.mod", "module @M@\n\ngo 1.26.0\n")
	writeExpanded(t, markerless, "services/stray/plugin.go", `package stray

import (
	"@M@/service"
)

func Plugin() service.Plugin { return nil }
`)
	if _, err := scan(markerless, false); err == nil {
		t.Error("scan accepted a Plugin function outside portal.go")
	}
}

// TestMissingPlugin checks the shape of the registration itself: portal.go
// with no Plugin function, two of them, or one that is a method or takes
// arguments, is refused with the directory named.
func TestMissingPlugin(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
	}{
		{"no Plugin", map[string]string{
			"services/a/portal.go": "package a\n",
		}},
		{"two Plugin functions", map[string]string{
			"services/a/portal.go": "package a\n\nfunc Plugin() service.Plugin { return nil }\n",
			"services/a/extra.go":  "package a\n\nfunc Plugin() service.Plugin { return nil }\n",
		}},
		{"Plugin is a method", map[string]string{
			"services/a/portal.go": "package a\n\ntype s struct{}\n\nfunc (s) Plugin() service.Plugin { return nil }\n",
		}},
		{"Plugin takes arguments", map[string]string{
			"services/a/portal.go": "package a\n\nfunc Plugin(cfg string) service.Plugin { return nil }\n",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, "go.mod", "module @M@\n\ngo 1.26.0\n")
			for rel, content := range tc.files {
				write(t, root, rel, content)
			}
			_, err := scan(root, false)
			if err == nil {
				t.Fatalf("scan accepted a portal.go without exactly one Plugin function")
			}
			if !strings.Contains(err.Error(), "services/a") {
				t.Errorf("error %q does not name services/a", err)
			}
			if !strings.Contains(err.Error(), "Plugin") {
				t.Errorf("error %q does not name Plugin", err)
			}
		})
	}
}

// TestSymlinkRefused checks that the walk refuses symlinks instead of
// following them out of the portal tree, and that a refusal produces no
// catalog.
func TestSymlinkRefused(t *testing.T) {
	outside := t.TempDir()
	writePortal(t, outside, "services/elsewhere", "elsewhere")

	symlinkedDir := t.TempDir()
	write(t, symlinkedDir, "go.mod", "module @M@\n\ngo 1.26.0\n")
	writePortal(t, symlinkedDir, "services/health", "health")
	if err := os.Symlink(filepath.Join(outside, "services"),
		filepath.Join(symlinkedDir, "services", "escape")); err != nil {
		t.Fatalf("symlink to a directory: %v", err)
	}
	_, err := scan(symlinkedDir, false)
	if err == nil {
		t.Error("scan followed a symlinked directory out of the portal tree")
	} else if !strings.Contains(err.Error(), "symlink") ||
		!strings.Contains(err.Error(), filepath.ToSlash("services/escape")) {
		t.Errorf("symlink error = %q, want it to name services/escape", err)
	}

	// A single symlinked file escapes the same way, and the check must not
	// depend on where the target is: an in-tree link is refused too, because
	// the same package can be read twice under two names.
	symlinkedFile := t.TempDir()
	write(t, symlinkedFile, "go.mod", "module @M@\n\ngo 1.26.0\n")
	writePortal(t, symlinkedFile, "services/health", "health")
	target := writePortal(t, symlinkedFile, "services/real", "real")
	if err := os.Symlink(target, filepath.Join(symlinkedFile, "services", "health", "alias.go")); err != nil {
		t.Fatalf("symlink to a file: %v", err)
	}
	if _, err := scan(symlinkedFile, false); err == nil {
		t.Error("scan accepted a symlinked file inside a portal package")
	} else if !strings.Contains(err.Error(), "symlink") {
		t.Errorf("symlink error = %q, want it to mention symlinks", err)
	}

	// The whole portal root being a link escapes the same way, and the refusal
	// must not depend on reaching the walk.
	linkedRoot := t.TempDir()
	write(t, linkedRoot, "go.mod", "module @M@\n\ngo 1.26.0\n")
	if err := os.Symlink(filepath.Join(outside, "services"),
		filepath.Join(linkedRoot, "services")); err != nil {
		t.Fatalf("symlink as the portal root: %v", err)
	}
	if _, err := scan(linkedRoot, false); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("scan accepted a symlinked services/: %v", err)
	}

	// The command line refuses as well, and writes nothing while doing so.
	var out bytes.Buffer
	if err := run([]string{"generate"}, symlinkedDir, &out); err == nil {
		t.Error("generate succeeded on a tree with a symlink")
	}
	if _, err := os.Stat(filepath.Join(symlinkedDir, generatedFile)); !os.IsNotExist(err) {
		t.Errorf("generate wrote a catalog over a symlinked tree: %v", err)
	}
}

// TestRejectsBrokenTrees checks the remaining refusals of the walk: a nested
// module, two packages in one directory, and registration behind a build
// constraint.
func TestRejectsBrokenTrees(t *testing.T) {
	cases := []struct {
		name  string
		write func(t *testing.T, root string)
		want  string
	}{
		{"nested module", func(t *testing.T, root string) {
			writePortal(t, root, "services/health", "health")
			write(t, root, "services/vendored/go.mod", "module @M@\n")
			writePortal(t, root, "services/vendored", "vendored")
		}, "nested module"},
		{"ambiguous packages", func(t *testing.T, root string) {
			writePortal(t, root, "services/health", "health")
			write(t, root, "services/health/other.go", "package different\n")
		}, "package"},
		{"conditional registration", func(t *testing.T, root string) {
			writePortal(t, root, "services/health", "health")
			write(t, root, "services/tagged/portal.go",
				"//go:build linux\n\npackage tagged\n\nfunc Plugin() service.Plugin { return nil }\n")
		}, "build constraint"},
		{"legacy build tag", func(t *testing.T, root string) {
			writePortal(t, root, "services/health", "health")
			write(t, root, "services/tagged/portal.go",
				"// +build windows\n\npackage tagged\n\nfunc Plugin() service.Plugin { return nil }\n")
		}, "build constraint"},
		{"unparseable portal.go", func(t *testing.T, root string) {
			writePortal(t, root, "services/health", "health")
			write(t, root, "services/broken/portal.go", "package broken\n\nfunc Plugin(")
		}, "services/broken"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, "go.mod", "module @M@\n\ngo 1.26.0\n")
			tc.write(t, root)
			_, err := scan(root, false)
			if err == nil {
				t.Fatalf("scan accepted %s", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

// TestRefusesUnbuildableRegistration checks the registrations that would pass
// the shape test and then fail or shift under the generated call: portal.go
// that imports "C" (so the whole file is cgo-only), a generic Plugin (which the
// generated pN.Plugin() cannot give type arguments), and a legacy build tag
// written the way go/build reads it but the naive prefix test missed.
func TestRefusesUnbuildableRegistration(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"cgo registration", `package a

import "C"

func Plugin() service.Plugin { return nil }
`, `import "C"`},
		{"generic Plugin", `package a

func Plugin[T any]() service.Plugin { return nil }
`, "generic"},
		{"legacy tag with two spaces", "//  +build windows\n\npackage a\n\nfunc Plugin() service.Plugin { return nil }\n",
			"build constraint"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := fixture(t)
			write(t, root, "services/a/portal.go", tc.body)
			_, err := scan(root, false)
			if err == nil {
				t.Fatalf("scan accepted %s", tc.name)
			}
			if !strings.Contains(err.Error(), "services/a") {
				t.Errorf("error %q does not name services/a", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

// TestScanRefusesForeignRoot checks the arguments of the walk: no root, no
// services tree, and a go.mod of another module are all refused.
func TestScanRefusesForeignRoot(t *testing.T) {
	empty := t.TempDir()
	if _, err := scan("", false); err == nil {
		t.Error("scan accepted an empty root")
	}
	if _, err := scan(empty, false); err == nil {
		t.Error("scan accepted a directory with no go.mod and no services/")
	}

	foreign := t.TempDir()
	write(t, foreign, "go.mod", "module example.com/other\n")
	writePortal(t, foreign, "services/health", "health")
	if _, err := scan(foreign, false); err == nil {
		t.Error("scan accepted a tree whose go.mod is not this module")
	} else if !strings.Contains(err.Error(), "example.com/other") {
		t.Errorf("error %q does not name the foreign module", err)
	}
}

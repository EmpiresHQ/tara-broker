package main

import (
	"bytes"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// scaffoldFixture builds a temporary repository with the three baseline
// portals registered, the tree a fourth portal is scaffolded into.
func scaffoldFixture(t *testing.T) string {
	t.Helper()
	root := fixture(t)
	writePortal(t, root, "services/health", "health")
	writePortal(t, root, "services/fines", "fines")
	writePortal(t, root, "services/eesti", "eesti")
	return root
}

// TestScaffoldFourthPortal checks the exact files "portalgen new" writes for
// the documented example command, that the generated code and tests are inert
// TODOs, and that the portal.pending marker keeps the new leaf out of the
// generated catalog until the author removes it.
func TestScaffoldFourthPortal(t *testing.T) {
	root := scaffoldFixture(t)
	var out bytes.Buffer
	err := run([]string{"new", "-dir", "health/providers/example", "-id", "example", "-flow", "native"}, root, &out)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	msg := out.String()
	for _, want := range []string{"services/health/providers/example", "portal.pending", "generate"} {
		if !strings.Contains(msg, want) {
			t.Errorf("new output = %q, want it to mention %q", msg, want)
		}
	}

	dir := "services/health/providers/example"
	entries, readErr := os.ReadDir(filepath.Join(root, filepath.FromSlash(dir)))
	if readErr != nil {
		t.Fatalf("read the scaffolded folder: %v", readErr)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	wantNames := []string{
		"README.md",
		"conformance_test.go",
		"fake_test.go",
		"integration_test.go",
		"portal.go",
		"portal.pending",
		"tools.go",
	}
	if strings.Join(names, ",") != strings.Join(wantNames, ",") {
		t.Errorf("scaffolded files = %v, want exactly %v", names, wantNames)
	}

	if pending := read(t, root, dir+"/portal.pending"); strings.TrimSpace(pending) == "" {
		t.Error("portal.pending is empty")
	}
	readme := read(t, root, dir+"/README.md")
	for _, want := range []string{
		"health/providers/example",
		"native",
		"portal.pending",
		"go run ./internal/portalgen generate",
		"Approved origin",
		"Identity evidence",
		"Time bounds",
		"Side effects",
		"Limits",
		"Unsupported",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md does not mention %q", want)
		}
	}

	portalGo := read(t, root, dir+"/portal.go")
	for _, want := range []string{"package example", "func Plugin() service.Plugin", "TODO", modulePath + "/service", modulePath + "/tara"} {
		if !strings.Contains(portalGo, want) {
			t.Errorf("portal.go does not contain %q", want)
		}
	}
	toolsGo := read(t, root, dir+"/tools.go")
	for _, want := range []string{"package example", `Name:         "example"`, "service.NoArguments", "additionalProperties", "TODO"} {
		if !strings.Contains(toolsGo, want) {
			t.Errorf("tools.go does not contain %q", want)
		}
	}

	for _, name := range []string{"portal.go", "tools.go", "fake_test.go", "conformance_test.go", "integration_test.go"} {
		src := read(t, root, dir+"/"+name)
		formatted, fmtErr := format.Source([]byte(src))
		if fmtErr != nil {
			t.Errorf("%s does not parse: %v", name, fmtErr)
			continue
		}
		if string(formatted) != src {
			t.Errorf("%s is not gofmt formatted", name)
		}
		if !strings.Contains(src, "TODO") {
			t.Errorf("%s carries no TODO marker", name)
		}
	}
	for _, name := range []string{"fake_test.go", "conformance_test.go", "integration_test.go"} {
		src := read(t, root, dir+"/"+name)
		if !strings.Contains(src, "t.Fatal") {
			t.Errorf("%s does not hold a failing line until filled in", name)
		}
	}

	// Zero registration while the marker is present.
	out.Reset()
	if err := run([]string{"generate"}, root, &out); err != nil {
		t.Fatalf("generate with a pending leaf: %v", err)
	}
	if got := out.String(); got != "wrote catalog/providers_gen.go (3 portals)\n" {
		t.Errorf("generate with a pending leaf = %q, want the three baseline portals", got)
	}
	gen := read(t, root, generatedFile)
	if strings.Contains(gen, "providers/example") {
		t.Errorf("the pending portal is registered in the catalog:\n%s", gen)
	}
	if err := run([]string{"generate", "-release"}, root, new(bytes.Buffer)); err == nil ||
		!strings.Contains(err.Error(), "portal.pending") {
		t.Errorf("generate -release with a pending leaf = %v, want a refusal naming the marker", err)
	}

	// Removing the marker makes the generated Plugin the fourth portal.
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(dir+"/portal.pending"))); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run([]string{"generate"}, root, &out); err != nil {
		t.Fatalf("generate after removing the marker: %v", err)
	}
	if got := out.String(); got != "wrote catalog/providers_gen.go (4 portals)\n" {
		t.Errorf("generate after removing the marker = %q, want four portals", got)
	}
	if gen := read(t, root, generatedFile); !strings.Contains(gen, modulePath+"/services/health/providers/example") {
		t.Error("the generated portal was not registered after removing the marker")
	}
}

// TestNoOverwrite checks that portalgen new never writes through a link, never
// leaves services/, refuses an existing package and validates its identifier,
// path and flow before touching the tree.
func TestNoOverwrite(t *testing.T) {
	newArgs := func(dir, id, flow string) []string {
		return []string{"new", "-dir", dir, "-id", id, "-flow", flow}
	}

	t.Run("symlinked parent", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "services", "health", "providers")); err != nil {
			t.Fatal(err)
		}
		err := run(newArgs("health/providers/example", "example", "native"), root, new(bytes.Buffer))
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Errorf("new through a symlinked parent = %v, want a symlink refusal", err)
		}
		entries, readErr := os.ReadDir(outside)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if len(entries) != 0 {
			t.Errorf("new wrote %d entry(ies) outside the repository", len(entries))
		}
	})

	t.Run("symlinked leaf", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		outside := t.TempDir()
		write(t, outside, "keep.txt", "do not touch\n")
		if err := os.MkdirAll(filepath.Join(root, "services", "health", "providers"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(root, "services", "health", "providers", "example")); err != nil {
			t.Fatal(err)
		}
		err := run(newArgs("health/providers/example", "example", "native"), root, new(bytes.Buffer))
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Errorf("new over a symlinked leaf = %v, want a symlink refusal", err)
		}
		if got := read(t, outside, "keep.txt"); got != "do not touch\n" {
			t.Error("new changed a file behind the linked leaf")
		}
		entries, readErr := os.ReadDir(outside)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if len(entries) != 1 {
			t.Errorf("new created %d new entry(ies) behind the linked leaf, want 0", len(entries)-1)
		}
	})

	t.Run("traversal", func(t *testing.T) {
		base := t.TempDir()
		root := filepath.Join(base, "repo")
		write(t, root, "go.mod", "module @M@\n\ngo 1.26.0\n")
		writePortal(t, root, "services/health", "health")
		absolute := filepath.ToSlash(filepath.Join(base, "absolute", "example"))
		cases := []struct {
			name string
			dir  string
		}{
			{"parent", "../outside"},
			{"nested", "health/../../outside"},
			{"absolute", absolute},
			{"double slash", "health//example"},
			{"dot segment", "health/./example"},
			{"backslash", `health\example`},
			{"reserved testdata", "testdata/example"},
			{"hidden segment", ".hidden/example"},
			{"internal", "health/internal/example"},
			{"top internal", "internal/example"},
			{"vendor", "health/vendor/example"},
			{"top vendor", "vendor/example"},
			{"windows con", "health/con/example"},
			{"windows prn", "health/prn/example"},
			{"windows aux", "health/aux/example"},
			{"windows nul", "health/nul/example"},
			{"windows com1", "health/com1/example"},
			{"windows lpt9", "health/lpt9/example"},
		}
		for _, tc := range cases {
			err := run(newArgs(tc.dir, "example", "native"), root, new(bytes.Buffer))
			if err == nil || !strings.Contains(err.Error(), "path") {
				t.Errorf("%s: new -dir %q = %v, want a path refusal", tc.name, tc.dir, err)
			}
			if !strings.HasPrefix(tc.dir, "/") && !strings.Contains(tc.dir, "..") {
				if _, statErr := os.Lstat(filepath.Join(root, "services", filepath.FromSlash(tc.dir))); statErr == nil {
					t.Errorf("%s: a refused new created services/%s", tc.name, tc.dir)
				}
			}
		}
		for _, outside := range []string{
			filepath.Join(base, "outside"),
			filepath.Join(base, "absolute"),
			filepath.Join(base, "example"),
			filepath.Join(root, "testdata"),
			filepath.Join(root, ".hidden"),
		} {
			if _, statErr := os.Lstat(outside); statErr == nil {
				t.Errorf("a refused new created %s", outside)
			}
		}
	})

	t.Run("existing package", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		const kept = "package example\n\n// kept\n"
		writeExpanded(t, root, "services/health/providers/example/portal.go", kept)
		err := run(newArgs("health/providers/example", "example", "native"), root, new(bytes.Buffer))
		if err == nil || !strings.Contains(err.Error(), "exists") {
			t.Errorf("new onto an existing package = %v, want an exists refusal", err)
		}
		if got := read(t, root, "services/health/providers/example/portal.go"); got != kept {
			t.Error("new overwrote the existing portal.go")
		}
		for _, name := range []string{"README.md", "portal.pending", "tools.go"} {
			if _, statErr := os.Lstat(filepath.Join(root, "services", "health", "providers", "example", name)); statErr == nil {
				t.Errorf("new created %s inside the existing package", name)
			}
		}
	})

	t.Run("existing empty directory", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		dir := filepath.Join(root, "services", "health", "providers", "example")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		err := run(newArgs("health/providers/example", "example", "native"), root, new(bytes.Buffer))
		if err == nil || !strings.Contains(err.Error(), "exists") {
			t.Errorf("new onto an existing empty folder = %v, want an exists refusal", err)
		}
		entries, readErr := os.ReadDir(dir)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if len(entries) != 0 {
			t.Errorf("new wrote %d file(s) into the existing folder", len(entries))
		}
	})

	t.Run("invalid identifier", func(t *testing.T) {
		for _, id := range []string{"Example", "ex-ample", "1example", "package", "näide", "ex.ample", "my_portal", "demo_test"} {
			root := fixture(t)
			writePortal(t, root, "services/health", "health")
			err := run(newArgs("health/providers/example", id, "native"), root, new(bytes.Buffer))
			if err == nil || !strings.Contains(err.Error(), "-id") {
				t.Errorf("new -id %q = %v, want an identifier refusal", id, err)
			}
			if _, statErr := os.Lstat(filepath.Join(root, "services", "health", "providers", "example")); statErr == nil {
				t.Errorf("new -id %q created a folder", id)
			}
		}
	})

	t.Run("invalid flow", func(t *testing.T) {
		for _, flow := range []string{"oauth", "telepathy", "Native"} {
			root := fixture(t)
			writePortal(t, root, "services/health", "health")
			err := run(newArgs("health/providers/example", "example", flow), root, new(bytes.Buffer))
			if err == nil || !strings.Contains(err.Error(), "flow") {
				t.Errorf("new -flow %q = %v, want a flow refusal", flow, err)
			}
			if _, statErr := os.Lstat(filepath.Join(root, "services", "health", "providers", "example")); statErr == nil {
				t.Errorf("new -flow %q created a folder", flow)
			}
		}
	})

	t.Run("duplicate service id", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		// The existing registered health service refuses a fresh folder.
		err := run(newArgs("health/providers/other", "health", "native"), root, new(bytes.Buffer))
		if err == nil || !strings.Contains(err.Error(), "service id") || !strings.Contains(err.Error(), "health") {
			t.Errorf("new with the existing health service id = %v, want a service id refusal", err)
		}
		if _, statErr := os.Lstat(filepath.Join(root, "services", "health", "providers", "other")); statErr == nil {
			t.Error("new created a folder for a duplicate service id")
		}

		// A pending portal's declared Name is found without running it, even
		// when the constant it returns lives in another file of the package.
		writeExpanded(t, root, "services/odd/name.go", `package odd

type Service struct{}

func (s *Service) Name() string { return serviceID }
`)
		writeExpanded(t, root, "services/odd/ids.go", `package odd

const serviceID = "aliased"
`)
		write(t, root, "services/odd/portal.pending", "pending\n")
		for _, id := range []string{"odd", "aliased"} {
			err := run(newArgs("health/providers/other", id, "native"), root, new(bytes.Buffer))
			if err == nil || !strings.Contains(err.Error(), "service id") || !strings.Contains(err.Error(), id) {
				t.Errorf("new with the pending %q service id = %v, want a service id refusal", id, err)
			}
		}
		if _, statErr := os.Lstat(filepath.Join(root, "services", "health", "providers", "other")); statErr == nil {
			t.Error("new created a folder for a pending portal's service id")
		}
	})

	t.Run("concurrent claim", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		const n = 8
		start := make(chan struct{})
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				errs[i] = run(newArgs("health/providers/example", "example", "native"), root, new(bytes.Buffer))
			}(i)
		}
		close(start)
		wg.Wait()
		wins := 0
		for _, err := range errs {
			switch {
			case err == nil:
				wins++
			case strings.Contains(err.Error(), "exists"):
			default:
				t.Errorf("concurrent new returned an unexpected error: %v", err)
			}
		}
		if wins != 1 {
			t.Errorf("%d concurrent invocations claimed the folder, want exactly 1", wins)
		}
		entries, readErr := os.ReadDir(filepath.Join(root, "services", "health", "providers", "example"))
		if readErr != nil {
			t.Fatalf("read the claimed folder: %v", readErr)
		}
		if len(entries) != 7 {
			t.Errorf("the claimed folder holds %d file(s), want the 7 scaffolded files", len(entries))
		}
	})

	t.Run("concurrent duplicate service id", func(t *testing.T) {
		root := fixture(t)
		writePortal(t, root, "services/health", "health")
		const n = 8
		start := make(chan struct{})
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				dir := fmt.Sprintf("health/providers/p%d", i)
				errs[i] = run(newArgs(dir, "unique", "native"), root, new(bytes.Buffer))
			}(i)
		}
		close(start)
		wg.Wait()
		wins := 0
		for _, err := range errs {
			if err == nil {
				wins++
				continue
			}
			if !strings.Contains(err.Error(), "service id") {
				t.Errorf("concurrent duplicate id returned an unexpected error: %v", err)
			}
		}
		if wins != 1 {
			t.Errorf("%d concurrent invocations claimed service id %q, want exactly 1", wins, "unique")
		}
		entries, readErr := os.ReadDir(filepath.Join(root, "services", "health", "providers"))
		if readErr != nil {
			t.Fatalf("read the providers folder: %v", readErr)
		}
		if len(entries) != 1 {
			t.Errorf("concurrent invocations created %d portal folders, want exactly 1", len(entries))
			return
		}
		files, readErr := os.ReadDir(filepath.Join(root, "services", "health", "providers", entries[0].Name()))
		if readErr != nil {
			t.Fatalf("read the claimed folder: %v", readErr)
		}
		if len(files) != 7 {
			t.Errorf("the claimed folder holds %d file(s), want the 7 scaffolded files", len(files))
		}
	})

	t.Run("pending marker written first", func(t *testing.T) {
		files, err := renderScaffold(scaffoldData{
			ID:         "example",
			Dir:        "health/providers/example",
			Flow:       "native",
			ModulePath: modulePath,
		})
		if err != nil {
			t.Fatalf("renderScaffold: %v", err)
		}
		if len(files) == 0 || files[0].name != pendingFile {
			t.Fatalf("first rendered file = %q, want %q before every Go source", files[0].name, pendingFile)
		}
	})

	t.Run("missing and stray arguments", func(t *testing.T) {
		root := fixture(t)
		cases := []struct {
			name string
			args []string
			want string
		}{
			{"no flags", []string{"new"}, "-dir"},
			{"no id", []string{"new", "-dir", "health/providers/example", "-flow", "native"}, "-id"},
			{"no flow", []string{"new", "-dir", "health/providers/example", "-id", "example"}, "-flow"},
			{"no dir", []string{"new", "-id", "example", "-flow", "native"}, "-dir"},
			{"unknown flag", []string{"new", "-dir", "health/providers/example", "-id", "example", "-flow", "native", "-nope", "x"}, "flag"},
			{"stray argument", []string{"new", "-dir", "health/providers/example", "-id", "example", "-flow", "native", "extra"}, "unexpected argument"},
		}
		for _, tc := range cases {
			err := run(tc.args, root, new(bytes.Buffer))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: new = %v, want an error containing %q", tc.name, err, tc.want)
			}
		}
	})
}

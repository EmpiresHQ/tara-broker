package main

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// modulePath is the module of this repository. The generated imports are built
// on it, and the go.mod of the tree being written must agree, because
// catalog/providers_gen.go is compiled inside this module.
const modulePath = "github.com/EmpiresHQ/tara-broker"

// The names the portal tree lives by. portalFile is the only file a package
// may register itself in, and pendingFile is the marker that says a package is
// work in progress and stays out of the catalog until it is finished.
const (
	portalDir   = "services"
	portalFile  = "portal.go"
	pendingFile = "portal.pending"
	moduleFile  = "go.mod"
	testDataDir = "testdata"
)

// portal is one discovered portal package: a production package under
// services/ that registers itself.
type portal struct {
	// rel is the package directory relative to the repository root, with
	// forward slashes, e.g. "services/health/providers/x".
	rel string
	// name is the Go package name declared by the files of that directory.
	name string
}

// importPath is the path the generated catalog imports this package under.
func (p portal) importPath() string {
	return modulePath + "/" + p.rel
}

// scan walks the portal tree under root/services and returns the packages that
// register themselves, sorted by import path. A portal.pending marker skips a
// package in development and fails the walk in release mode. Symlinks, nested
// modules, ambiguous packages and registration behind a build constraint are
// all refused, so a catalog can never be built out of anything but reviewed
// source.
func scan(root string, release bool) ([]portal, error) {
	if root == "" {
		return nil, fmt.Errorf("scan: no repository directory given")
	}
	if err := checkModule(root); err != nil {
		return nil, err
	}
	base := filepath.Join(root, portalDir)
	info, err := os.Lstat(base)
	if err != nil {
		return nil, fmt.Errorf("scan: no %s/ directory in %s: %w", portalDir, root, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("scan: %s is a symlink: the portal tree is walked as it is, links are not followed", portalDir)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("scan: %s is not a directory", portalDir)
	}

	// First the whole tree, so that a symlink or a nested module is refused
	// wherever it hides, then the packages in directory order.
	var dirs []string
	err = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("scan: %s is a symlink: the portal tree is walked as it is, links are not followed",
				relOf(root, path))
		}
		if !d.IsDir() {
			if d.Name() == moduleFile {
				return fmt.Errorf("scan: %s is a nested module: every portal belongs to %s",
					relOf(root, path), modulePath)
			}
			return nil
		}
		if path != base && skipDir(d.Name()) {
			return fs.SkipDir
		}
		dirs = append(dirs, path)
		return nil
	})
	if err != nil {
		return nil, err
	}

	var portals []portal
	for _, dir := range dirs {
		p, registered, err := scanDir(root, dir, release)
		if err != nil {
			return nil, err
		}
		if registered {
			portals = append(portals, p)
		}
	}
	sort.Slice(portals, func(i, j int) bool { return portals[i].rel < portals[j].rel })
	return portals, nil
}

// skipDir reports the directories of a portal tree that hold no portal:
// fixtures and anything the go tool does not build either.
func skipDir(name string) bool {
	return name == testDataDir || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// scanDir decides about one directory: registered portal, not a portal, or a
// refusal. A directory without production Go files is not a package for us, so
// neither a parent of nested portals nor a folder of fixtures has to register.
func scanDir(root, dir string, release bool) (portal, bool, error) {
	rel := relOf(root, dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return portal{}, false, err
	}
	var goFiles []string
	pending := false
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		switch name := e.Name(); {
		case name == pendingFile:
			pending = true
		case strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go"):
			goFiles = append(goFiles, name)
		}
	}
	// The order of parsing decides which of two package names a refusal names,
	// so it is fixed here instead of left to the directory order.
	sort.Strings(goFiles)

	// A marker is a statement about the directory, with or without code in it.
	if pending && release {
		return portal{}, false, fmt.Errorf(
			"scan: %s carries %s: a release build registers no pending portal, remove the marker or the package",
			rel, pendingFile)
	}
	if len(goFiles) == 0 || pending {
		return portal{}, false, nil
	}

	files, name, err := parseProduction(dir, rel, goFiles)
	if err != nil {
		return portal{}, false, err
	}
	if err := checkRegistration(rel, files); err != nil {
		return portal{}, false, err
	}
	return portal{rel: rel, name: name}, true, nil
}

// parseProduction parses the non-test files of one directory and refuses a
// directory whose files do not agree on a single package name.
func parseProduction(dir, rel string, goFiles []string) (map[string]*ast.File, string, error) {
	fset := token.NewFileSet()
	files := make(map[string]*ast.File, len(goFiles))
	pkg := ""
	for _, fname := range goFiles {
		f, err := parser.ParseFile(fset, filepath.Join(dir, fname), nil, parser.ParseComments)
		if err != nil {
			return nil, "", fmt.Errorf("scan: %s: %s does not parse: %w", rel, fname, err)
		}
		files[fname] = f
		if pkg == "" {
			pkg = f.Name.Name
		} else if pkg != f.Name.Name {
			return nil, "", fmt.Errorf("scan: %s: ambiguous packages %s and %s in one directory",
				rel, pkg, f.Name.Name)
		}
	}
	return files, pkg, nil
}

// checkRegistration requires the unconditional portal.go with exactly one
// Plugin function, and nothing like a second registration anywhere else in the
// package.
func checkRegistration(rel string, files map[string]*ast.File) error {
	portalAST, ok := files[portalFile]
	if !ok {
		return fmt.Errorf("scan: %s has no %s: a production package under %s/ registers itself there or carries %s",
			rel, portalFile, portalDir, pendingFile)
	}
	if hasBuildConstraint(portalAST) {
		return fmt.Errorf("scan: %s: %s carries a build constraint: registration must be unconditional",
			rel, portalFile)
	}
	if importsCgo(portalAST) {
		return fmt.Errorf("scan: %s: %s has import \"C\": the go tool compiles that file with cgo, so the registration is not unconditional after all",
			rel, portalFile)
	}

	decls := 0
	owner := ""
	var plugin *ast.FuncDecl
	for _, fname := range sortedKeys(files) {
		f := files[fname]
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Name.Name != "Plugin" {
				continue
			}
			decls++
			owner = fname
			plugin = fd
			if hasBuildConstraint(f) {
				return fmt.Errorf("scan: %s: Plugin in %s carries a build constraint: registration must be unconditional",
					rel, fname)
			}
		}
	}
	switch {
	case decls == 0:
		return fmt.Errorf("scan: %s: %s declares no Plugin function", rel, portalFile)
	case decls > 1:
		return fmt.Errorf("scan: %s: %d Plugin functions in one package, want exactly one", rel, decls)
	case owner != portalFile:
		return fmt.Errorf("scan: %s: Plugin is declared in %s, want it in %s", rel, owner, portalFile)
	}
	return checkPluginSignature(rel, plugin)
}

// checkPluginSignature holds the author to the contract of section 6: func
// Plugin() service.Plugin, with no arguments and no type parameters.
func checkPluginSignature(rel string, plugin *ast.FuncDecl) error {
	if plugin.Type.TypeParams != nil && plugin.Type.TypeParams.NumFields() > 0 {
		return fmt.Errorf("scan: %s: Plugin is generic: the catalog calls pN.Plugin() with no type arguments, so a generic constructor cannot be registered", rel)
	}
	if n := plugin.Type.Params.NumFields(); n != 0 {
		return fmt.Errorf("scan: %s: Plugin takes %d arguments, want Plugin() service.Plugin", rel, n)
	}
	if plugin.Type.Results == nil || plugin.Type.Results.NumFields() != 1 ||
		!isServicePlugin(plugin.Type.Results.List[0].Type) {
		return fmt.Errorf("scan: %s: Plugin must return exactly one service.Plugin", rel)
	}
	return nil
}

func isServicePlugin(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "service" && sel.Sel.Name == "Plugin"
}

// importsCgo reports the cgo pseudo-import of a parsed file: go/parser takes it
// for a normal import, but the go tool compiles a file that has it with cgo.
func importsCgo(f *ast.File) bool {
	for _, imp := range f.Imports {
		if path, err := strconv.Unquote(imp.Path.Value); err == nil && path == "C" {
			return true
		}
	}
	return false
}

// hasBuildConstraint reports whether anything above the package clause of a
// parsed file is a build constraint, in the current or the old form, recognised
// with the same package the go tool uses so that a legacy tag is not missed
// because of the spaces after its slashes. A constraint is not evaluated here:
// it is a reason to refuse.
func hasBuildConstraint(f *ast.File) bool {
	for _, group := range f.Comments {
		if group.Pos() > f.Package {
			break
		}
		for _, c := range group.List {
			if constraint.IsGoBuild(c.Text) || constraint.IsPlusBuild(c.Text) {
				return true
			}
		}
	}
	return false
}

// checkModule makes sure the generated imports can resolve: the tree must be
// this module.
func checkModule(root string) error {
	data, err := os.ReadFile(filepath.Join(root, moduleFile))
	if err != nil {
		return fmt.Errorf("scan: no %s in %s: %w", moduleFile, root, err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "module "); ok {
			mod := strings.Trim(strings.TrimSpace(rest), `"`)
			if mod == "" {
				return fmt.Errorf("scan: %s declares an empty module", moduleFile)
			}
			if mod != modulePath {
				return fmt.Errorf("scan: %s declares module %s, this generator writes imports for %s",
					moduleFile, mod, modulePath)
			}
			return nil
		}
	}
	return fmt.Errorf("scan: %s declares no module", moduleFile)
}

func relOf(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(rel)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

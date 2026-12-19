package main

import (
	"bytes"
	"embed"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/template"
)

// templateFS holds the embedded scaffolds of "portalgen new". Every generated
// folder is rendered from these templates alone: no file is copied from a real
// portal, so a scaffold never carries somebody else's measured assumptions.
//
//go:embed templates
var templateFS embed.FS

// pendingContent is the portal.pending marker of a scaffolded folder. The
// catalog skips a folder that carries it in development and a release build
// refuses it (scan.go).
const pendingContent = "This folder is a scaffolded portal and is pending.\n" +
	"Fill in README.md with the measured evidence, implement the portal and its\n" +
	"tests, then remove this marker and run:\n\n" +
	"\tgo run ./internal/portalgen generate\n"

// templateFiles maps each embedded template to the file it renders.
var templateFiles = []struct {
	template string
	name     string
	goSource bool
}{
	{"templates/portal.go.tmpl", "portal.go", true},
	{"templates/tools.go.tmpl", "tools.go", true},
	{"templates/fake_test.go.tmpl", "fake_test.go", true},
	{"templates/conformance_test.go.tmpl", "conformance_test.go", true},
	{"templates/integration_test.go.tmpl", "integration_test.go", true},
	{"templates/README.md.tmpl", "README.md", false},
}

var (
	// identifierPattern is a lower-case Go package and service identifier. It
	// allows no underscore: the service name must also pass the conformance
	// service-name rule, and a name ending in _test would collide with an
	// external Go test package.
	identifierPattern = regexp.MustCompile(`^[a-z][a-z0-9]*$`)
	// dirSegmentPattern is one directory below services/. The scan ignores
	// testdata and directories starting with a dot or underscore, so a
	// scaffold refuses to hide a portal in one.
	dirSegmentPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
)

// reservedDirSegments are the directory elements the Go tool refuses or treats
// specially in an import path: internal is only visible inside its own tree,
// vendor is never importable by the module path, and the Windows device names
// are rejected as import path elements on every platform.
var reservedDirSegments = map[string]bool{
	"internal": true,
	"vendor":   true,
	"con":      true,
	"prn":      true,
	"aux":      true,
	"nul":      true,
	"com1":     true,
	"com2":     true,
	"com3":     true,
	"com4":     true,
	"com5":     true,
	"com6":     true,
	"com7":     true,
	"com8":     true,
	"com9":     true,
	"lpt1":     true,
	"lpt2":     true,
	"lpt3":     true,
	"lpt4":     true,
	"lpt5":     true,
	"lpt6":     true,
	"lpt7":     true,
	"lpt8":     true,
	"lpt9":     true,
}

// newFlows is the set of login flows a scaffold can name. Only the flows with
// an approved provider or measured route in this tree are accepted; a new
// protocol gets a provider package and a flow row before it can be scaffolded.
var newFlows = map[string]bool{
	"native": true, // the portal's own login through providers/direct
	"govsso": true, // TARA through GovSSO, with the 12 h cap
	"smit":   true, // TARA reached directly from the portal, with no GovSSO cap
}

// scaffoldData is what every template may use. The values are the validated
// command line arguments and the repository module path.
type scaffoldData struct {
	ID         string
	Dir        string
	Flow       string
	ModulePath string
}

// renderedFile is one file of a scaffold before anything is written.
type renderedFile struct {
	name string
	data []byte
}

// runNew is the "new" command: scaffold one pending portal folder below
// services/. Every argument is validated and the whole folder rendered before
// the first directory is created, so a refused command writes nothing.
func runNew(args []string, root string, out io.Writer) error {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("dir", "", "portal folder below services/, for example health/providers/example")
	id := fs.String("id", "", "lower-case service and Go package identifier, for example example")
	flow := fs.String("flow", "", "login flow: native, govsso or smit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q: new takes none", fs.Arg(0))
	}
	if root == "" {
		return errors.New("new: no repository directory given")
	}
	parts, err := validateNewArgs(*dir, *id, *flow)
	if err != nil {
		return err
	}
	if err := checkModule(root); err != nil {
		return err
	}
	data := scaffoldData{ID: *id, Dir: *dir, Flow: *flow, ModulePath: modulePath}
	if err := writeScaffold(root, parts, data); err != nil {
		return err
	}
	fmt.Fprintf(out, "scaffolded services/%s (portal.pending; remove the marker, then run: go run ./internal/portalgen generate)\n",
		strings.Join(parts, "/"))
	return nil
}

// validateNewArgs checks the directory, identifier and flow explicitly. Every
// refusal names the flag it is about.
func validateNewArgs(dir, id, flow string) ([]string, error) {
	if dir == "" {
		return nil, errors.New("new: -dir is required: a path below services/, for example health/providers/example")
	}
	parts, err := validateDir(dir)
	if err != nil {
		return nil, err
	}
	if id == "" {
		return nil, errors.New("new: -id is required: a lower-case service and Go package identifier")
	}
	if err := validateID(id); err != nil {
		return nil, err
	}
	if flow == "" {
		return nil, errors.New("new: -flow is required: native, govsso or smit")
	}
	if !newFlows[flow] {
		return nil, fmt.Errorf("new: -flow %q is not a known login flow: want native, govsso or smit", flow)
	}
	return parts, nil
}

// validateDir splits a scaffold folder into safe path segments below services/.
func validateDir(dir string) ([]string, error) {
	if strings.HasPrefix(dir, "/") {
		return nil, fmt.Errorf("new: -dir %q: path must be relative to services/", dir)
	}
	if strings.Contains(dir, `\`) {
		return nil, fmt.Errorf("new: -dir %q: path must use forward slashes", dir)
	}
	parts := strings.Split(dir, "/")
	for _, part := range parts {
		switch part {
		case "", ".", "..":
			return nil, fmt.Errorf("new: -dir %q: path segments must not be empty, %q or %q", dir, ".", "..")
		}
		if part == testDataDir {
			return nil, fmt.Errorf("new: -dir %q: path segment %q is reserved for fixtures", dir, part)
		}
		if reservedDirSegments[part] {
			return nil, fmt.Errorf("new: -dir %q: path segment %q prevents a catalog import", dir, part)
		}
		if strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") {
			return nil, fmt.Errorf("new: -dir %q: path segment %q must not start with %q or %q", dir, part, ".", "_")
		}
		if !dirSegmentPattern.MatchString(part) {
			return nil, fmt.Errorf("new: -dir %q: path segment %q must be lower-case ASCII letters, digits, %q or %q",
				dir, part, "-", "_")
		}
	}
	return parts, nil
}

// validateID checks that id is a package and service name the catalog can
// import and the analyzer accepts.
func validateID(id string) error {
	if !identifierPattern.MatchString(id) {
		return fmt.Errorf("new: -id %q: want lower-case ASCII letters and digits, starting with a letter", id)
	}
	if token.Lookup(id).IsKeyword() {
		return fmt.Errorf("new: -id %q is a Go keyword", id)
	}
	if id == "main" {
		return fmt.Errorf("new: -id %q: a portal cannot be package main", id)
	}
	return nil
}

// writeScaffold refuses links, escapes, collisions and duplicate service ids,
// renders every file first, serializes the duplicate-id check and scaffold
// creation across invocations, claims the one leaf folder exclusively and
// writes portal.pending before any Go source.
func writeScaffold(root string, parts []string, data scaffoldData) error {
	base := filepath.Join(root, portalDir)
	info, err := os.Lstat(base)
	if err != nil {
		return fmt.Errorf("new: no %s/ directory in %s: %w", portalDir, root, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("new: %s is a symlink: the scaffold writes inside the repository only", portalDir)
	}
	if !info.IsDir() {
		return fmt.Errorf("new: %s is not a directory", portalDir)
	}

	files, err := renderScaffold(data)
	if err != nil {
		return err
	}
	unlock, err := lockServices(base)
	if err != nil {
		return err
	}
	defer unlock()

	target := base
	for _, part := range parts {
		target = filepath.Join(target, part)
	}
	cur := base
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			// The rest of the path does not exist either.
			break
		}
		if err != nil {
			return err
		}
		rel := relOf(root, cur)
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("new: %s is a symlink: the scaffold writes inside the repository only", rel)
		}
		if i == len(parts)-1 {
			return fmt.Errorf("new: %s already exists: refusing to overwrite an existing folder", rel)
		}
		if !info.IsDir() {
			return fmt.Errorf("new: %s exists and is not a directory", rel)
		}
	}

	// Another invocation may create the leaf while this one scans the tree; the
	// exclusive mkdir below decides the winner, so the scan ignores that path.
	ids, err := claimedServiceIDs(root, target)
	if err != nil {
		return err
	}
	if ids[data.ID] {
		return fmt.Errorf("new: service id %q is already declared by an existing or pending portal", data.ID)
	}

	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(target, 0o755); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("new: %s already exists: refusing to overwrite an existing folder", relOf(root, target))
		}
		return err
	}
	var written []string
	for _, f := range files {
		path := filepath.Join(target, f.name)
		created, err := writeOwnFile(path, f.data)
		if created {
			written = append(written, path)
		}
		if err != nil {
			// The leaf was claimed exclusively by this invocation, so only the
			// files it created itself are rolled back; the empty leaf is removed
			// and anything else left in it is never touched.
			for _, done := range written {
				_ = os.Remove(done)
			}
			_ = os.Remove(target)
			return err
		}
	}
	return nil
}

// lockServices holds an exclusive advisory lock on services/ from the
// duplicate-id check until the new folder is fully written. flock excludes
// other goroutines in this process and other processes alike, so two
// concurrent commands can never claim one service id in two folders. Locking
// the existing directory leaves no lock file in the tree.
func lockServices(base string) (func(), error) {
	f, err := os.Open(base)
	if err != nil {
		return nil, fmt.Errorf("new: lock %s: %w", portalDir, err)
	}
	fd := int(f.Fd())
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("new: lock %s: %w", portalDir, err)
	}
	return func() {
		_ = syscall.Flock(fd, syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// writeOwnFile creates one file exclusively and reports whether this call
// created it, so a rollback never removes somebody else's file.
func writeOwnFile(path string, data []byte) (bool, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return false, err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return true, err
	}
	if err := f.Close(); err != nil {
		return true, err
	}
	return true, nil
}

// claimedServiceIDs walks services/, registered and pending portals alike, and
// collects every service identifier already declared there. It only reads and
// parses plain Go files: no plugin code is ever executed. The package name of
// every production package counts, together with every string literal a Name
// method returns (directly or through a package constant). The target leaf is
// skipped because the exclusive mkdir decides a concurrent claim.
func claimedServiceIDs(root, target string) (map[string]bool, error) {
	ids := make(map[string]bool)
	base := filepath.Join(root, portalDir)
	err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("new: %s is a symlink: service names are read from plain files only", relOf(root, path))
		}
		if !d.IsDir() {
			return nil
		}
		if path == target {
			return fs.SkipDir
		}
		if path != base && skipDir(d.Name()) {
			return fs.SkipDir
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		var goFiles []string
		for _, e := range entries {
			name := e.Name()
			if e.Type()&fs.ModeSymlink != 0 {
				return fmt.Errorf("new: %s is a symlink: service names are read from plain files only", relOf(root, filepath.Join(path, name)))
			}
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			goFiles = append(goFiles, name)
		}
		sort.Strings(goFiles)
		if len(goFiles) == 0 {
			return nil
		}
		files, pkg, err := parseProduction(path, relOf(root, path), goFiles)
		if err != nil {
			return err
		}
		if pkg != "" {
			ids[pkg] = true
		}
		collectServiceNameLiterals(files, ids)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// collectServiceNameLiterals adds every string a Name method of these files
// returns, resolving a package-level constant when the return names one. The
// constants are collected from all production files of the package first, so
// a Name method may return a constant declared in a different file.
func collectServiceNameLiterals(files map[string]*ast.File, ids map[string]bool) {
	consts := make(map[string]string)
	for _, file := range files {
		for name, value := range stringConsts(file) {
			consts[name] = value
		}
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || fd.Name.Name != "Name" {
				continue
			}
			if fd.Type.Params.NumFields() != 0 || fd.Type.Results == nil || fd.Type.Results.NumFields() != 1 {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				ret, ok := n.(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					return true
				}
				switch v := ret.Results[0].(type) {
				case *ast.BasicLit:
					if v.Kind == token.STRING {
						if s, err := strconv.Unquote(v.Value); err == nil && s != "" {
							ids[s] = true
						}
					}
				case *ast.Ident:
					if s, ok := consts[v.Name]; ok && s != "" {
						ids[s] = true
					}
				}
				return true
			})
		}
	}
}

// stringConsts returns the string constants declared in one file.
func stringConsts(file *ast.File) map[string]string {
	consts := make(map[string]string)
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				lit, ok := vs.Values[i].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				if s, err := strconv.Unquote(lit.Value); err == nil {
					consts[name.Name] = s
				}
			}
		}
	}
	return consts
}

// renderScaffold renders every template with data and formats the Go sources
// before anything touches the file system. portal.pending comes first, so a
// concurrent reader never sees Go sources in a folder that is not marked
// pending yet.
func renderScaffold(data scaffoldData) ([]renderedFile, error) {
	tmpl, err := template.New("portalgen").Option("missingkey=error").ParseFS(templateFS, "templates/*.tmpl")
	if err != nil {
		return nil, err
	}
	files := make([]renderedFile, 0, len(templateFiles)+1)
	files = append(files, renderedFile{name: pendingFile, data: []byte(pendingContent)})
	for _, spec := range templateFiles {
		var buf bytes.Buffer
		if err := tmpl.ExecuteTemplate(&buf, filepath.Base(spec.template), data); err != nil {
			return nil, fmt.Errorf("new: template %s: %w", spec.template, err)
		}
		out := buf.Bytes()
		if spec.goSource {
			formatted, err := format.Source(out)
			if err != nil {
				return nil, fmt.Errorf("new: template %s does not render Go source: %w", spec.template, err)
			}
			out = formatted
		}
		files = append(files, renderedFile{name: spec.name, data: out})
	}
	return files, nil
}

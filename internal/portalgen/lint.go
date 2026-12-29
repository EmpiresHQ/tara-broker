package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// allowedStdlibImports is the reviewed standard-library subset a provider or
// portal production file may use (contracts section 1): pure data, encoding,
// URL, text, validation, context and time types, with net/http restricted to
// its Header, Status* and Method* selectors below.
var allowedStdlibImports = map[string]bool{
	"bytes":           true,
	"cmp":             true,
	"context":         true,
	"crypto/rand":     true,
	"encoding/base64": true,
	"encoding/hex":    true,
	"encoding/json":   true,
	"errors":          true,
	"fmt":             true,
	"maps":            true,
	"math":            true,
	"net/http":        true,
	"net/url":         true,
	"regexp":          true,
	"slices":          true,
	"sort":            true,
	"strconv":         true,
	"strings":         true,
	"time":            true,
	"unicode":         true,
	"unicode/utf8":    true,
}

// allowedPortalThirdPartyImports is the one reviewed third-party package a
// portal production file may import: strict HTML parsing with golang.org/x/net/html.
// No other x/net package or third-party import is admitted, and providers get none.
var allowedPortalThirdPartyImports = map[string]bool{
	"golang.org/x/net/html": true,
}

// allowedPortalStdlibImports are standard-library packages permitted only in
// portal production source: encoding/xml parses the navigation reply.
var allowedPortalStdlibImports = map[string]bool{
	"encoding/xml": true,
}

// allowedProviderModules and allowedPortalModules are the module-internal
// rows of contracts section 1 for providers/** and services/**.
var (
	allowedProviderModules = map[string]bool{"authn": true}
	allowedPortalModules   = map[string]bool{
		"tara":              true,
		"service":           true,
		"authn":             true,
		"providers/govsso":  true,
		"providers/direct":  true,
		"providers/dokobit": true,
	}
)

// testModuleExceptions are the extra module imports contracts section 1 lets
// test files use on top of their package's row. Sibling portals are never in
// it: a portal test may not depend on another portal.
var testModuleExceptions = map[string]bool{
	"tara/taratest":       true,
	"testutil/fakeportal": true,
	"testutil/writecheck": true,
	"testutil/storetest":  true,
	"store":               true,
	"service":             true,
	"authn":               true,
	"authn/authntest":     true,
}

// forbiddenTimeSelectors are the real-time functions of contracts section 2.
var forbiddenTimeSelectors = map[string]bool{
	"Now":       true,
	"Sleep":     true,
	"After":     true,
	"NewTimer":  true,
	"NewTicker": true,
	"AfterFunc": true,
	"Tick":      true,
}

// finding is one lint complaint, printed as path:line: message.
type finding struct {
	rel  string
	line int
	msg  string
}

func (f finding) String() string {
	if f.line > 0 {
		return fmt.Sprintf("%s:%d: %s", f.rel, f.line, f.msg)
	}
	return fmt.Sprintf("%s: %s", f.rel, f.msg)
}

// parsedFile is one parsed Go file of a provider or plugin package.
type parsedFile struct {
	rel  string
	file *ast.File
	fset *token.FileSet
}

// fileImports maps local package names to import paths and records dot
// imports, so aliases never bypass a selector or call check.
type fileImports struct {
	localOf map[string]string
	dot     map[string]bool
}

func collectImports(file *ast.File) fileImports {
	imp := fileImports{localOf: make(map[string]string), dot: make(map[string]bool)}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		local := defaultLocalName(path)
		if spec.Name != nil {
			switch spec.Name.Name {
			case ".":
				imp.dot[path] = true
				continue
			case "_":
				continue
			default:
				local = spec.Name.Name
			}
		}
		imp.localOf[local] = path
	}
	return imp
}

func localNamesFor(imp fileImports, path string) map[string]bool {
	out := make(map[string]bool)
	for local, p := range imp.localOf {
		if p == path {
			out[local] = true
		}
	}
	return out
}

// lintTree runs the AST rules over every provider and plugin production file
// under root, including build-constrained files, enforces the package-specific
// test import rows, and requires the two runnable kit tests in every active
// portal package. It reports all findings at once.
func lintTree(root string, portals []portal) error {
	if root == "" {
		return errors.New("lint: no repository directory given")
	}
	var findings []finding
	for _, base := range []struct {
		name    string
		kind    string
		modules map[string]bool
	}{
		{"providers", "provider", allowedProviderModules},
		{"services", "portal", allowedPortalModules},
	} {
		dirs, err := walkSourceDirs(root, base.name)
		if err != nil {
			return err
		}
		for _, dir := range dirs {
			found, err := lintDir(root, dir, base.kind, base.modules)
			if err != nil {
				return err
			}
			findings = append(findings, found...)
		}
	}
	findings = append(findings, checkPortalTests(root, portals)...)
	return joinFindings(findings)
}

// walkSourceDirs lists every package directory below base, including
// directories with test files only. Symlinks and nested modules are refused,
// and testdata, dot and underscore directories are skipped like the portal
// scan.
func walkSourceDirs(root, base string) ([]string, error) {
	dir := filepath.Join(root, filepath.FromSlash(base))
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("lint: %s is a symlink: provider and portal source is read from plain files only", base)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("lint: %s is not a directory", base)
	}
	var dirs []string
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("lint: %s is a symlink: provider and portal source is read from plain files only",
				relOf(root, path))
		}
		if !d.IsDir() {
			if d.Name() == moduleFile {
				return fmt.Errorf("lint: %s is a nested module: every provider and portal belongs to %s",
					relOf(root, path), modulePath)
			}
			return nil
		}
		if path != dir && skipDir(d.Name()) {
			return fs.SkipDir
		}
		dirs = append(dirs, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(dirs)
	return dirs, nil
}

// lintDir checks the test imports of one provider or plugin package, parses
// every production file and applies the file rules and the package-wide
// mutable-var rule.
func lintDir(root, dir, kind string, allowedModules map[string]bool) ([]finding, error) {
	dirRel := relOf(root, dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names, testNames []string
	for _, e := range entries {
		name := e.Name()
		if e.Type()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("lint: %s is a symlink: provider and portal source is read from plain files only",
				dirRel+"/"+name)
		}
		if e.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		if strings.HasSuffix(name, "_test.go") {
			testNames = append(testNames, name)
		} else {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	sort.Strings(testNames)

	var findings []finding
	for _, name := range testNames {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			return nil, fmt.Errorf("lint: %s/%s does not parse: %w", dirRel, name, err)
		}
		pf := parsedFile{rel: dirRel + "/" + name, file: file, fset: fset}
		findings = append(findings, lintTestImports(pf, kind, allowedModules)...)
	}

	var files []parsedFile
	packageVars := make(map[string]bool)
	for _, name := range names {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("lint: %s/%s does not parse: %w", dirRel, name, err)
		}
		pf := parsedFile{rel: dirRel + "/" + name, file: file, fset: fset}
		files = append(files, pf)
		fileFindings, vars := lintFile(pf, kind, allowedModules)
		findings = append(findings, fileFindings...)
		for name := range vars {
			packageVars[name] = true
		}
	}
	if len(files) == 0 || len(packageVars) == 0 {
		return findings, nil
	}
	for _, pf := range files {
		findings = append(findings, checkMutations(pf, packageVars)...)
	}
	return findings, nil
}

// lintTestImports enforces the package-specific module import rows on test
// files: the package row plus the shared test exceptions, never a sibling
// portal.
func lintTestImports(pf parsedFile, kind string, allowedModules map[string]bool) []finding {
	allowed := make(map[string]bool, len(allowedModules)+len(testModuleExceptions))
	for m := range allowedModules {
		allowed[m] = true
	}
	for m := range testModuleExceptions {
		allowed[m] = true
	}
	var findings []finding
	for _, spec := range pf.file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if !strings.HasPrefix(path, modulePath+"/") {
			continue
		}
		modRel := strings.TrimPrefix(path, modulePath+"/")
		if !allowed[modRel] {
			findings = append(findings, finding{
				rel:  pf.rel,
				line: pf.fset.Position(spec.Pos()).Line,
				msg:  fmt.Sprintf("import %q is not allowed in %s test source", path, kind),
			})
		}
	}
	return findings
}

// importReason classifies an import that the provider and portal allowlist
// refuses.
func importReason(path string) string {
	switch path {
	case "unsafe":
		return "unsafe code is not allowed"
	case "C":
		return "cgo is not allowed"
	case "os", "io/fs", "path/filepath", "io/ioutil":
		return "no file system or environment access"
	case "os/exec", "syscall", "plugin":
		return "no process execution"
	case "log", "log/slog":
		return "provider and portal source does not log"
	case "net", "net/rpc", "net/smtp", "net/mail", "net/textproto", "net/http/pprof", "net/http/httputil":
		return "no raw networking"
	default:
		return "not in the reviewed provider and portal subset"
	}
}

func defaultLocalName(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[i+1:]
	}
	return path
}

func httpSelectorAllowed(name string) bool {
	return name == "Header" || strings.HasPrefix(name, "Status") || strings.HasPrefix(name, "Method")
}

// lintFile applies the per-file rules: imports and aliases, net/http, time,
// context and fmt selectors, package-level declaration tables, init functions,
// goroutines and compiler directives. It also returns the package-level var
// names it saw.
func lintFile(pf parsedFile, kind string, allowedModules map[string]bool) ([]finding, map[string]bool) {
	var findings []finding
	at := func(pos token.Pos, msg string) {
		findings = append(findings, finding{rel: pf.rel, line: pf.fset.Position(pos).Line, msg: msg})
	}

	imports := collectImports(pf.file)
	for _, imp := range pf.file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			at(imp.Pos(), "unreadable import path")
			continue
		}
		if imp.Name != nil {
			switch imp.Name.Name {
			case ".":
				at(imp.Pos(), fmt.Sprintf("dot import %q is not allowed", path))
				continue
			case "_":
				at(imp.Pos(), fmt.Sprintf("blank import %q is not allowed", path))
				continue
			}
		}
		switch {
		case strings.HasPrefix(path, modulePath+"/"):
			modRel := strings.TrimPrefix(path, modulePath+"/")
			if !allowedModules[modRel] {
				at(imp.Pos(), fmt.Sprintf("import %q is not allowed in %s source", path, kind))
			}
		case allowedStdlibImports[path]:
		case kind == "portal" && allowedPortalStdlibImports[path]:
		case kind == "portal" && allowedPortalThirdPartyImports[path]:
		default:
			at(imp.Pos(), fmt.Sprintf("import %q is not allowed: %s", path, importReason(path)))
		}
	}

	httpNames := localNamesFor(imports, "net/http")
	timeNames := localNamesFor(imports, "time")
	contextNames := localNamesFor(imports, "context")
	fmtNames := localNamesFor(imports, "fmt")

	// Package-level declarations: only inert declaration tables, fixed errors,
	// compiled regexes and interface assertions are allowed, and their
	// initializers are checked recursively.
	vars := make(map[string]bool)
	for _, decl := range pf.file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if len(vs.Values) == 0 {
					if name.Name == "_" {
						continue
					}
					at(name.Pos(), fmt.Sprintf("package-level var %q has no immutable initializer", name.Name))
					continue
				}
				value := vs.Values[len(vs.Values)-1]
				if len(vs.Values) > 1 && i < len(vs.Values) {
					value = vs.Values[i]
				}
				if name.Name == "_" {
					if assertionInitializer(vs, value, imports.localOf) || immutableInitializer(value, imports.localOf) {
						continue
					}
					at(name.Pos(), `package-level var "_" has an initializer that is not an immutable declaration`)
					continue
				}
				vars[name.Name] = true
				if !immutableInitializer(value, imports.localOf) {
					at(name.Pos(), fmt.Sprintf(
						"package-level var %q is not an allowed immutable declaration table or compiled regexp",
						name.Name))
				}
			}
		}
	}

	// Compiler directives other than a build constraint are refused: they can
	// escape the reviewed source rules (linkname, noescape and friends).
	for _, group := range pf.file.Comments {
		for _, c := range group.List {
			if directive, ok := strings.CutPrefix(c.Text, "//go:"); ok {
				name := directive
				if i := strings.IndexAny(name, " \t"); i >= 0 {
					name = name[:i]
				}
				if name != "build" {
					at(c.Pos(), fmt.Sprintf("directive %q is not allowed in provider or portal source",
						"//go:"+name))
				}
			}
		}
	}

	for _, decl := range pf.file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fd.Recv == nil && fd.Name.Name == "init" {
			at(fd.Pos(), "init functions are not allowed")
		}
	}

	ast.Inspect(pf.file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.GoStmt:
			at(node.Pos(), "go statements are not allowed: provider and portal source runs no goroutines")
		case *ast.CallExpr:
			if id, ok := node.Fun.(*ast.Ident); ok && (id.Name == "print" || id.Name == "println") {
				at(node.Pos(), fmt.Sprintf(
					"built-in %s is not allowed: provider and portal source does not log", id.Name))
			}
		case *ast.SelectorExpr:
			id, ok := node.X.(*ast.Ident)
			if !ok {
				return true
			}
			if httpNames[id.Name] && !httpSelectorAllowed(node.Sel.Name) {
				at(node.Pos(), fmt.Sprintf(
					"net/http selector %q is not allowed: only Header, Status* and Method* are permitted",
					id.Name+"."+node.Sel.Name))
			}
			if timeNames[id.Name] && forbiddenTimeSelectors[node.Sel.Name] {
				at(node.Pos(), fmt.Sprintf(
					"time.%s is not allowed: provider and portal source takes a tara.Clock", node.Sel.Name))
			}
			if contextNames[id.Name] && node.Sel.Name == "AfterFunc" {
				at(node.Pos(), "context.AfterFunc is not allowed: provider and portal source runs no goroutines")
			}
			if fmtNames[id.Name] && (node.Sel.Name == "Print" || node.Sel.Name == "Printf" || node.Sel.Name == "Println") {
				at(node.Pos(), fmt.Sprintf(
					"fmt.%s is not allowed: provider and portal source does not log", node.Sel.Name))
			}
		}
		return true
	})
	return findings, vars
}

// assertionInitializer recognises the interface assertion form
// var _ SomeInterface = (*Concrete)(nil) or = concrete{} that existing portals
// use to prove they satisfy the contract.
func assertionInitializer(vs *ast.ValueSpec, value ast.Expr, localOf map[string]string) bool {
	if vs.Type == nil {
		return false
	}
	switch e := value.(type) {
	case *ast.CompositeLit:
		return immutableInitializer(e, localOf)
	case *ast.CallExpr:
		if len(e.Args) != 1 {
			return false
		}
		arg, ok := unwrapParen(e.Args[0]).(*ast.Ident)
		if !ok || arg.Name != "nil" {
			return false
		}
		_, ok = unwrapParen(e.Fun).(*ast.StarExpr)
		return ok
	}
	return false
}

// immutableInitializer reports whether expr is one of the inert forms a
// package-level declaration table, fixed error or compiled regexp may use. It
// checks composite literal elements and constructor arguments recursively.
func immutableInitializer(expr ast.Expr, localOf map[string]string) bool {
	switch e := expr.(type) {
	case *ast.BasicLit, *ast.Ident:
		return true
	case *ast.SelectorExpr:
		return immutableInitializer(e.X, localOf)
	case *ast.ParenExpr:
		return immutableInitializer(e.X, localOf)
	case *ast.UnaryExpr:
		return e.Op != token.AND && immutableInitializer(e.X, localOf)
	case *ast.BinaryExpr:
		return immutableInitializer(e.X, localOf) && immutableInitializer(e.Y, localOf)
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if !immutableInitializer(elt, localOf) {
				return false
			}
		}
		return true
	case *ast.KeyValueExpr:
		return immutableInitializer(e.Key, localOf) && immutableInitializer(e.Value, localOf)
	case *ast.CallExpr:
		sel, ok := e.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return false
		}
		path := localOf[id.Name]
		allowed := false
		switch {
		case path == "errors" && sel.Sel.Name == "New":
			allowed = true
		case path == modulePath+"/tara" && sel.Sel.Name == "Errf":
			allowed = true
		case path == "regexp" && sel.Sel.Name == "MustCompile":
			allowed = true
		}
		if !allowed {
			return false
		}
		for _, arg := range e.Args {
			if !immutableInitializer(arg, localOf) {
				return false
			}
		}
		return true
	}
	return false
}

func unwrapParen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

// rootIdent returns the base identifier of an assignment target such as
// x, x[i], x.f or *x.
func rootIdent(expr ast.Expr) (string, bool) {
	for {
		switch e := expr.(type) {
		case *ast.Ident:
			return e.Name, true
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.SelectorExpr:
			expr = e.X
		case *ast.StarExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		default:
			return "", false
		}
	}
}

// mutScope is one lexical block: the names it declares and, for locals that
// alias a package-level collection, the original package variable.
type mutScope struct {
	decls   map[string]bool
	aliases map[string]string
}

// mutWalker resolves mutations through lexical scopes: a shadowing local does
// not hide an outer mutation, and a local alias of a package-level collection
// still points at the package-backed value.
type mutWalker struct {
	pf          parsedFile
	packageVars map[string]bool
	imports     map[string]string
	scopes      []mutScope
	reported    map[string]bool
	findings    []finding
}

// checkMutations refuses a package-level var that is written to anywhere in
// the package, directly, through a local alias or through a mutating helper.
func checkMutations(pf parsedFile, packageVars map[string]bool) []finding {
	w := &mutWalker{
		pf:          pf,
		packageVars: packageVars,
		imports:     collectImports(pf.file).localOf,
		reported:    make(map[string]bool),
	}
	for _, decl := range pf.file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		w.push()
		w.declareFields(fd.Recv)
		if fd.Type != nil {
			w.declareFields(fd.Type.Params)
			w.declareFields(fd.Type.Results)
		}
		w.walkStmts(fd.Body.List)
		w.pop()
	}
	return w.findings
}

func (w *mutWalker) push() {
	w.scopes = append(w.scopes, mutScope{
		decls:   make(map[string]bool),
		aliases: make(map[string]string),
	})
}

func (w *mutWalker) pop() {
	w.scopes = w.scopes[:len(w.scopes)-1]
}

func (w *mutWalker) declare(name, alias string) {
	if name == "" || name == "_" {
		return
	}
	top := &w.scopes[len(w.scopes)-1]
	top.decls[name] = true
	if alias != "" {
		top.aliases[name] = alias
	} else {
		delete(top.aliases, name)
	}
}

func (w *mutWalker) declareFields(fl *ast.FieldList) {
	if fl == nil {
		return
	}
	for _, field := range fl.List {
		for _, name := range field.Names {
			w.declare(name.Name, "")
		}
	}
}

func (w *mutWalker) declaredHere(name string) bool {
	return w.scopes[len(w.scopes)-1].decls[name]
}

func (w *mutWalker) lookup(name string) (bool, string) {
	for i := len(w.scopes) - 1; i >= 0; i-- {
		if w.scopes[i].decls[name] {
			return true, w.scopes[i].aliases[name]
		}
	}
	return false, ""
}

func (w *mutWalker) setAlias(name, alias string) {
	for i := len(w.scopes) - 1; i >= 0; i-- {
		if w.scopes[i].decls[name] {
			if alias != "" {
				w.scopes[i].aliases[name] = alias
			} else {
				delete(w.scopes[i].aliases, name)
			}
			return
		}
	}
}

func (w *mutWalker) originOfName(name string) (string, bool) {
	if declared, alias := w.lookup(name); declared {
		if alias != "" {
			return alias, true
		}
		return "", false
	}
	if w.packageVars[name] {
		return name, true
	}
	return "", false
}

func (w *mutWalker) originOfExpr(expr ast.Expr) (string, bool) {
	id, ok := unwrapParen(expr).(*ast.Ident)
	if !ok {
		return "", false
	}
	return w.originOfName(id.Name)
}

func (w *mutWalker) rootOrigin(expr ast.Expr) (string, bool) {
	name, ok := rootIdent(expr)
	if !ok {
		return "", false
	}
	return w.originOfName(name)
}

// targetOrigin classifies an assignment target: a bare local variable rebinds
// only that local, while an indexed or selected local alias still mutates the
// package-backed collection behind it.
func (w *mutWalker) targetOrigin(expr ast.Expr) (string, bool) {
	if id, ok := unwrapParen(expr).(*ast.Ident); ok {
		if declared, _ := w.lookup(id.Name); declared {
			return "", false
		}
		if w.packageVars[id.Name] {
			return id.Name, true
		}
		return "", false
	}
	name, ok := rootIdent(expr)
	if !ok {
		return "", false
	}
	return w.originOfName(name)
}

func (w *mutWalker) report(pos token.Pos, origin string) {
	line := w.pf.fset.Position(pos).Line
	key := fmt.Sprintf("%d:%s", line, origin)
	if w.reported[key] {
		return
	}
	w.reported[key] = true
	w.findings = append(w.findings, finding{
		rel:  w.pf.rel,
		line: line,
		msg:  fmt.Sprintf("package-level var %q is mutated: provider and portal source keeps no mutable caches", origin),
	})
}

func (w *mutWalker) walkStmts(list []ast.Stmt) {
	for _, stmt := range list {
		w.walkStmt(stmt)
	}
}

func (w *mutWalker) walkStmt(stmt ast.Stmt) {
	if stmt == nil {
		return
	}
	switch st := stmt.(type) {
	case *ast.BlockStmt:
		w.push()
		w.walkStmts(st.List)
		w.pop()
	case *ast.ExprStmt:
		w.walkExpr(st.X)
	case *ast.AssignStmt:
		w.walkAssign(st)
	case *ast.IncDecStmt:
		if origin, ok := w.targetOrigin(st.X); ok {
			w.report(st.X.Pos(), origin)
		}
		w.walkExpr(st.X)
	case *ast.DeclStmt:
		w.walkDecl(st)
	case *ast.ReturnStmt:
		for _, result := range st.Results {
			w.walkExpr(result)
		}
	case *ast.IfStmt:
		w.push()
		w.walkStmt(st.Init)
		w.walkExpr(st.Cond)
		w.walkStmt(st.Body)
		w.walkStmt(st.Else)
		w.pop()
	case *ast.ForStmt:
		w.push()
		w.walkStmt(st.Init)
		w.walkExpr(st.Cond)
		w.walkStmt(st.Post)
		w.walkStmt(st.Body)
		w.pop()
	case *ast.RangeStmt:
		w.walkRange(st)
	case *ast.SwitchStmt:
		w.push()
		w.walkStmt(st.Init)
		w.walkExpr(st.Tag)
		for _, clause := range st.Body.List {
			w.push()
			if cc, ok := clause.(*ast.CaseClause); ok {
				for _, expr := range cc.List {
					w.walkExpr(expr)
				}
				w.walkStmts(cc.Body)
			}
			w.pop()
		}
		w.pop()
	case *ast.TypeSwitchStmt:
		w.walkTypeSwitch(st)
	case *ast.SelectStmt:
		for _, clause := range st.Body.List {
			w.push()
			if cc, ok := clause.(*ast.CommClause); ok {
				w.walkStmt(cc.Comm)
				w.walkStmts(cc.Body)
			}
			w.pop()
		}
	case *ast.LabeledStmt:
		w.walkStmt(st.Stmt)
	case *ast.DeferStmt:
		w.walkExpr(st.Call)
	case *ast.GoStmt:
		w.walkExpr(st.Call)
	case *ast.SendStmt:
		w.walkExpr(st.Chan)
		w.walkExpr(st.Value)
	}
}

func (w *mutWalker) walkAssign(st *ast.AssignStmt) {
	for _, rhs := range st.Rhs {
		w.walkExpr(rhs)
	}
	for _, lhs := range st.Lhs {
		w.walkExpr(lhs)
	}
	rhsAlias := func(i int) string {
		expr := st.Rhs[0]
		if len(st.Rhs) > 1 && i < len(st.Rhs) {
			expr = st.Rhs[i]
		}
		if origin, ok := w.originOfExpr(expr); ok {
			return origin
		}
		return ""
	}
	if st.Tok == token.DEFINE {
		for i, lhs := range st.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				if origin, ok := w.targetOrigin(lhs); ok {
					w.report(lhs.Pos(), origin)
				}
				continue
			}
			if id.Name == "_" {
				continue
			}
			alias := rhsAlias(i)
			if w.declaredHere(id.Name) {
				w.setAlias(id.Name, alias)
			} else {
				w.declare(id.Name, alias)
			}
		}
		return
	}
	for i, lhs := range st.Lhs {
		if origin, ok := w.targetOrigin(lhs); ok {
			w.report(lhs.Pos(), origin)
		}
		if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
			if declared, _ := w.lookup(id.Name); declared {
				w.setAlias(id.Name, rhsAlias(i))
			}
		}
	}
}

func (w *mutWalker) walkDecl(st *ast.DeclStmt) {
	gen, ok := st.Decl.(*ast.GenDecl)
	if !ok {
		return
	}
	for _, spec := range gen.Specs {
		vs, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		for _, value := range vs.Values {
			w.walkExpr(value)
		}
		if gen.Tok != token.VAR && gen.Tok != token.CONST {
			continue
		}
		for i, name := range vs.Names {
			alias := ""
			if gen.Tok == token.VAR && len(vs.Values) > 0 {
				expr := vs.Values[len(vs.Values)-1]
				if len(vs.Values) > 1 && i < len(vs.Values) {
					expr = vs.Values[i]
				}
				if origin, ok := w.originOfExpr(expr); ok {
					alias = origin
				}
			}
			w.declare(name.Name, alias)
		}
	}
}

func (w *mutWalker) walkRange(st *ast.RangeStmt) {
	w.walkExpr(st.X)
	w.push()
	if st.Tok == token.DEFINE {
		if id, ok := st.Key.(*ast.Ident); ok && id.Name != "_" {
			w.declare(id.Name, "")
		}
		if id, ok := st.Value.(*ast.Ident); ok && id.Name != "_" {
			w.declare(id.Name, "")
		}
	} else {
		w.walkExpr(st.Key)
		w.walkExpr(st.Value)
	}
	w.walkStmt(st.Body)
	w.pop()
}

func (w *mutWalker) walkTypeSwitch(st *ast.TypeSwitchStmt) {
	w.push()
	w.walkStmt(st.Init)
	bound := ""
	switch assign := st.Assign.(type) {
	case *ast.AssignStmt:
		for _, rhs := range assign.Rhs {
			w.walkExpr(rhs)
		}
		if len(assign.Lhs) == 1 {
			if id, ok := assign.Lhs[0].(*ast.Ident); ok {
				bound = id.Name
			}
		}
	case *ast.ExprStmt:
		w.walkExpr(assign.X)
	}
	for _, clause := range st.Body.List {
		w.push()
		if cc, ok := clause.(*ast.CaseClause); ok {
			if bound != "" && bound != "_" {
				w.declare(bound, "")
			}
			for _, expr := range cc.List {
				w.walkExpr(expr)
			}
			w.walkStmts(cc.Body)
		}
		w.pop()
	}
	w.pop()
}

func (w *mutWalker) walkExpr(expr ast.Expr) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *ast.CallExpr:
		w.checkMutatingCall(e)
		w.walkExpr(e.Fun)
		for _, arg := range e.Args {
			w.walkExpr(arg)
		}
	case *ast.FuncLit:
		w.push()
		if e.Type != nil {
			w.declareFields(e.Type.Params)
			w.declareFields(e.Type.Results)
		}
		if e.Body != nil {
			w.walkStmts(e.Body.List)
		}
		w.pop()
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			w.walkExpr(elt)
		}
	case *ast.KeyValueExpr:
		w.walkExpr(e.Key)
		w.walkExpr(e.Value)
	case *ast.IndexExpr:
		w.walkExpr(e.X)
		w.walkExpr(e.Index)
	case *ast.IndexListExpr:
		w.walkExpr(e.X)
		for _, index := range e.Indices {
			w.walkExpr(index)
		}
	case *ast.SliceExpr:
		w.walkExpr(e.X)
		w.walkExpr(e.Low)
		w.walkExpr(e.High)
		w.walkExpr(e.Max)
	case *ast.SelectorExpr:
		w.walkExpr(e.X)
	case *ast.StarExpr:
		w.walkExpr(e.X)
	case *ast.UnaryExpr:
		w.walkExpr(e.X)
	case *ast.BinaryExpr:
		w.walkExpr(e.X)
		w.walkExpr(e.Y)
	case *ast.ParenExpr:
		w.walkExpr(e.X)
	case *ast.TypeAssertExpr:
		w.walkExpr(e.X)
	}
}

// unwrapGeneric strips parentheses and generic type-argument instantiations
// from a call target, so maps.Copy[K](...) resolves the same as maps.Copy(...).
func unwrapGeneric(expr ast.Expr) ast.Expr {
	for {
		switch e := expr.(type) {
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.ParenExpr:
			expr = e.X
		default:
			return expr
		}
	}
}

// checkMutatingCall reports the builtins and reviewed helper calls that write
// into a package-backed collection through their first argument.
func (w *mutWalker) checkMutatingCall(call *ast.CallExpr) {
	fun := unwrapGeneric(call.Fun)
	if id, ok := fun.(*ast.Ident); ok {
		switch id.Name {
		case "delete", "clear", "copy", "append":
			if len(call.Args) > 0 {
				if origin, ok := w.rootOrigin(call.Args[0]); ok {
					w.report(call.Pos(), origin)
				}
			}
		}
		return
	}
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	// Set, Add and Del are the mutating methods of the shared header and query
	// maps (net/http.Header and net/url.Values); a package-backed receiver or a
	// local alias of one is a mutable package cache.
	switch sel.Sel.Name {
	case "Set", "Add", "Del":
		if origin, ok := w.rootOrigin(sel.X); ok {
			w.report(call.Pos(), origin)
		}
	}
	pkgIdent, ok := sel.X.(*ast.Ident)
	if !ok {
		return
	}
	var mutating []string
	switch w.imports[pkgIdent.Name] {
	case "maps":
		mutating = []string{"Copy", "DeleteFunc", "Insert"}
	case "slices":
		mutating = []string{
			"Sort", "SortFunc", "SortStableFunc", "Reverse", "Insert", "Replace",
			"Delete", "DeleteFunc", "Compact", "CompactFunc", "Rotate",
		}
	case "sort":
		mutating = []string{"Slice", "SliceStable", "Sort", "Strings", "Ints", "Float64s"}
	}
	if len(mutating) == 0 || len(call.Args) == 0 {
		return
	}
	for _, name := range mutating {
		if sel.Sel.Name == name {
			if origin, ok := w.rootOrigin(call.Args[0]); ok {
				w.report(call.Pos(), origin)
			}
			return
		}
	}
}

// checkPortalTests requires a runnable TestConformance and TestPortalLifecycle
// in the portal package's own test files, and requires them to call
// taratest.CheckProvider and taratest.CheckPortal respectively. A test-only
// fixture package elsewhere is not production source and never satisfies the
// requirement.
func checkPortalTests(root string, portals []portal) []finding {
	required := []string{"TestConformance", "TestPortalLifecycle"}
	expectedCalls := map[string]string{
		"TestConformance":     "CheckProvider",
		"TestPortalLifecycle": "CheckPortal",
	}
	var findings []finding
	for _, p := range portals {
		dir := filepath.Join(root, filepath.FromSlash(p.rel))
		entries, err := os.ReadDir(dir)
		if err != nil {
			findings = append(findings, finding{rel: p.rel, msg: fmt.Sprintf("cannot read portal package: %v", err)})
			continue
		}
		state := make(map[string]string)
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, "_test.go") {
				continue
			}
			if e.Type()&fs.ModeSymlink != 0 {
				findings = append(findings, finding{
					rel: p.rel + "/" + name,
					msg: "test file is a symlink: kit tests are read from plain files only",
				})
				continue
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ParseComments)
			if err != nil {
				findings = append(findings, finding{rel: p.rel + "/" + name, msg: "test file does not parse"})
				continue
			}
			constrained := hasBuildConstraint(file)
			imports := collectImports(file)
			for _, decl := range file.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Recv != nil {
					continue
				}
				tn := fd.Name.Name
				if tn != required[0] && tn != required[1] {
					continue
				}
				next := "runnable"
				switch {
				case constrained:
					next = "constrained"
				case !isKitTestFunc(fd):
					next = "signature"
				case !callsKit(imports, fd, expectedCalls[tn]):
					next = "no-call"
				}
				if state[tn] == "runnable" {
					continue
				}
				if next == "runnable" || state[tn] == "" || state[tn] == "no-call" || state[tn] == "signature" {
					if state[tn] == "constrained" && next != "runnable" {
						continue
					}
					state[tn] = next
				}
			}
		}
		for _, tn := range required {
			switch state[tn] {
			case "runnable":
			case "constrained":
				findings = append(findings, finding{rel: p.rel, msg: tn + " is behind a build constraint and cannot run"})
			case "signature":
				findings = append(findings, finding{
					rel: p.rel,
					msg: tn + " is not a runnable test function (want func " + tn + "(t *testing.T))",
				})
			case "no-call":
				findings = append(findings, finding{
					rel: p.rel,
					msg: tn + " does not call taratest." + expectedCalls[tn],
				})
			default:
				findings = append(findings, finding{rel: p.rel, msg: "missing " + tn})
			}
		}
	}
	return findings
}

// callsKit reports whether the test body calls taratest.<expected>, through
// the default import name, an alias or a dot import. The lint does not try to
// prove control flow; the fixed kit subtests in go test -json prove the kit
// really ran.
func callsKit(imports fileImports, fd *ast.FuncDecl, expected string) bool {
	if fd.Body == nil {
		return false
	}
	names := localNamesFor(imports, modulePath+"/tara/taratest")
	dot := imports.dot[modulePath+"/tara/taratest"]
	found := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			id, ok := fun.X.(*ast.Ident)
			if ok && names[id.Name] && fun.Sel.Name == expected {
				found = true
			}
		case *ast.Ident:
			if dot && fun.Name == expected {
				found = true
			}
		}
		return true
	})
	return found
}

// isKitTestFunc reports whether fd has the exact go test signature
// func Name(t *testing.T).
func isKitTestFunc(fd *ast.FuncDecl) bool {
	if fd.Recv != nil || fd.Type.Params == nil || len(fd.Type.Params.List) != 1 {
		return false
	}
	field := fd.Type.Params.List[0]
	if len(field.Names) != 1 {
		return false
	}
	if fd.Type.Results != nil && len(fd.Type.Results.List) != 0 {
		return false
	}
	star, ok := field.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "testing" && sel.Sel.Name == "T"
}

// joinFindings renders all findings deterministically, or nil when clean.
func joinFindings(findings []finding) error {
	if len(findings) == 0 {
		return nil
	}
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].rel != findings[j].rel {
			return findings[i].rel < findings[j].rel
		}
		if findings[i].line != findings[j].line {
			return findings[i].line < findings[j].line
		}
		return findings[i].msg < findings[j].msg
	})
	lines := make([]string, len(findings))
	for i, f := range findings {
		lines[i] = f.String()
	}
	return errors.New(strings.Join(lines, "\n"))
}

// checkCatalog refuses a missing, symlinked or stale generated catalog.
func checkCatalog(root string, portals []portal) error {
	data, err := render(portals)
	if err != nil {
		return err
	}
	path := filepath.Join(root, filepath.FromSlash(generatedFile))
	if err := refuseLink(root, filepath.Dir(path)); err != nil {
		return err
	}
	if err := refuseLink(root, path); err != nil {
		return err
	}
	existing, readErr := os.ReadFile(path)
	if readErr == nil && bytes.Equal(existing, data) {
		return nil
	}
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return fmt.Errorf("read %s: %w", generatedFile, readErr)
	}
	return fmt.Errorf("%s is stale: run go run ./internal/portalgen generate", generatedFile)
}

// testEvent is one line of go test -json output. Only the fields the kit check
// needs are decoded.
type testEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
}

// fixedKitSubtests are the fixed-named subtests every active plugin's two kit
// tests emit: CheckProvider's always-run checks and CheckPortal's lifecycle
// phases. A top-level pass without these is not evidence that the kit ran.
var fixedKitSubtests = map[string][]string{
	"TestConformance": {
		"declarations",
		"tools/names",
		"tools/stored",
		"stateless",
		"service/liveness",
		"service/complete-login",
	},
	"TestPortalLifecycle": {
		"setup",
		"login",
		"call",
		"wrong-subject",
		"maintenance",
		"recovery",
		"expiry",
		"revocation",
		"disable",
	},
}

// checkKitResults verifies that every active portal package has a passing
// result for TestConformance and TestPortalLifecycle and for every fixed kit
// subtest of both, and that no kit subtest was skipped or failed. A skipped,
// failed, misplaced or absent result is refused.
func checkKitResults(portals []portal, results io.Reader) error {
	outcomes, err := readTestOutcomes(results)
	if err != nil {
		return err
	}
	var findings []finding
	for _, p := range portals {
		out := outcomes[p.importPath()]
		required := make(map[string]bool)
		for _, top := range []string{"TestConformance", "TestPortalLifecycle"} {
			required[top] = true
			findings = append(findings, checkTestOutcome(p.rel, top, out[top])...)
			for _, sub := range fixedKitSubtests[top] {
				name := top + "/" + sub
				required[name] = true
				findings = append(findings, checkTestOutcome(p.rel, name, out[name])...)
			}
		}
		var extra []string
		for name := range out {
			if required[name] {
				continue
			}
			if strings.HasPrefix(name, "TestConformance/") || strings.HasPrefix(name, "TestPortalLifecycle/") {
				extra = append(extra, name)
			}
		}
		sort.Strings(extra)
		for _, name := range extra {
			findings = append(findings, checkTestOutcome(p.rel, name, out[name])...)
		}
	}
	return joinFindings(findings)
}

// checkTestOutcome turns one terminal test result into a finding unless it is
// a pass.
func checkTestOutcome(rel, name, action string) []finding {
	switch action {
	case "pass":
		return nil
	case "":
		return []finding{{rel: rel, msg: name + " has no result in go test -json output"}}
	case "skip":
		return []finding{{rel: rel, msg: name + " was skipped"}}
	case "fail":
		return []finding{{rel: rel, msg: name + " failed"}}
	default:
		return []finding{{rel: rel, msg: name + " has unexpected test action " + strconv.Quote(action)}}
	}
}

// readTestOutcomes maps each package and test name to its terminal go test
// action. A skip or failure is preserved even when another run of the same test
// reported pass (go test -count=2). Unreadable lines are reported without
// repeating their content, so a test log can never leak through the error.
func readTestOutcomes(results io.Reader) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string)
	scanner := bufio.NewScanner(results)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for line := 1; scanner.Scan(); line++ {
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		var ev testEvent
		if err := json.Unmarshal([]byte(text), &ev); err != nil {
			return nil, fmt.Errorf("unreadable go test -json output on line %d", line)
		}
		if ev.Package == "" || ev.Test == "" {
			continue
		}
		switch ev.Action {
		case "pass", "fail", "skip":
		default:
			continue
		}
		if out[ev.Package] == nil {
			out[ev.Package] = make(map[string]string)
		}
		current := out[ev.Package][ev.Test]
		switch {
		case current == "fail":
		case ev.Action == "fail":
			out[ev.Package][ev.Test] = "fail"
		case current == "skip":
		case ev.Action == "skip":
			out[ev.Package][ev.Test] = "skip"
		case current == "":
			out[ev.Package][ev.Test] = ev.Action
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("unreadable go test -json output: %w", err)
	}
	return out, nil
}

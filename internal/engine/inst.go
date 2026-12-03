package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

func (e *engine) instOptions() *instrument.Options {
	excl := map[string]bool{}
	for _, m := range e.cfg.ExcludeMutators {
		excl[m] = true
	}
	return &instrument.Options{RTImport: e.rtImport, Module: e.modPath, AridCallees: e.cfg.AridCallees, Disabled: e.disabled, ExcludeMutators: excl, MutateNoise: e.cfg.MutateNoise}
}

// instrument instruments the target packages whose inputs changed, reusing the
// cached instrumentation of the others, and writes the build overlay.
func (e *engine) instrument(ctx context.Context) error {
	api := map[string]string{}
	var need []*pkgData
	for _, ip := range e.order {
		d := e.pkgs[ip]
		if !d.target {
			continue
		}
		var parts []string
		for _, n := range d.list.GoFiles {
			parts = append(parts, n, e.next.Hashes[e.rel(filepath.Join(d.list.Dir, n))].Hash)
		}
		for _, dep := range d.list.Deps {
			if _, ok := e.pkgs[dep]; ok {
				parts = append(parts, dep, e.apiHash(dep, api))
			}
		}
		parts = append(parts, "modules", e.modulesHash(d.list.Deps)) // the types of other modules
		parts = append(parts, "probes only", strconv.FormatBool(d.probeOnly),
			"arid", strings.Join(e.cfg.AridCallees, ","), "exclude", strings.Join(e.cfg.ExcludeMutators, ","),
			"noise", strconv.FormatBool(e.cfg.MutateNoise))
		d.inputHash = hashStrings(parts...)
		old := e.snap.Packages[ip]
		if old != nil && old.InputHash == d.inputHash {
			// The sites that did not compile still do not; once the code or
			// the types it uses change, they may.
			for _, f := range old.Files {
				for _, m := range f.Mutants {
					if m.CompileError {
						e.disabled[m.Key] = true
					}
				}
			}
			if e.overlaysExist(old) {
				d.files = old.Files
				continue
			}
		}
		need = append(need, d)
	}
	if len(need) > 0 {
		e.logf("instrumenting %d of %d packages", len(need), e.targetCount())
		if err := e.instrumentPkgs(ctx, need); err != nil {
			return err
		}
	}
	for _, ip := range e.order {
		d := e.pkgs[ip]
		if d.target {
			e.setPkgState(d)
		}
	}
	if err := e.instrumentTests(); err != nil {
		return err
	}
	e.indexScopes()
	return e.writeOverlay()
}

func (e *engine) targetCount() int {
	n := 0
	for _, d := range e.pkgs {
		if d.target {
			n++
		}
	}
	return n
}

func (e *engine) overlaysExist(ps *PkgState) bool {
	for _, f := range ps.Files {
		if _, err := os.Stat(filepath.Join(e.cache, f.Out)); err != nil { // every file has one (instrumentPkg)
			return false
		}
	}
	return true
}

// apiHash hashes a package's declarations without function bodies: what
// other packages' instrumentation can depend on.
func (e *engine) apiHash(ip string, memo map[string]string) string {
	if h, ok := memo[ip]; ok {
		return h
	}
	d := e.pkgs[ip]
	var parts []string
	fset := token.NewFileSet()
	for _, n := range d.list.GoFiles {
		path := filepath.Join(d.list.Dir, n)
		src, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			parts = append(parts, n, "unparsable", e.next.Hashes[e.rel(path)].Hash)
			continue
		}
		tf := fset.File(f.Pos())
		parts = append(parts, n)
		for _, decl := range f.Decls {
			end := decl.End()
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Body != nil {
				end = fd.Body.Lbrace
			}
			parts = append(parts, instrument.TokenHash(src[tf.Offset(decl.Pos()):tf.Offset(end)]))
		}
	}
	h := hashStrings(parts...)
	memo[ip] = h
	return h
}

type importerFunc func(path string) (*types.Package, error)

func (f importerFunc) Import(path string) (*types.Package, error) { return f(path) }

// importsOf returns what the packages import, through their import maps
// (vendoring), without the pseudo-packages C and unsafe, sorted.
func importsOf(pkgs []*pkgData) []string {
	imports := map[string]struct{}{}
	for _, d := range pkgs {
		for _, imp := range d.list.Imports {
			if m, ok := d.list.ImportMap[imp]; ok {
				imp = m
			}
			if imp != "C" && imp != "unsafe" {
				imports[imp] = struct{}{}
			}
		}
	}
	return slices.Sorted(maps.Keys(imports))
}

// langVersion returns the language version go/types takes for the go line of
// go.mod ("1.27.1" gives "go1.27"), "" for none.
func langVersion(goLine string) string {
	if parts := strings.SplitN(goLine, ".", 3); len(parts) >= 2 {
		return "go" + parts[0] + "." + parts[1]
	}
	return ""
}

// gcImporter imports packages from the export data the go command built
// (exports, by import path): the engine's importer.
func gcImporter(fset *token.FileSet, exports map[string]string) types.Importer {
	return importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		f := exports[path]
		if f == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(f)
	})
}

// instrumentPkgs type-checks the packages from source, importing their
// dependencies from the export data the go command builds, and instruments
// each in turn: its syntax and type information are let go before the next
// is checked. A package that does not type-check is not mutated.
func (e *engine) instrumentPkgs(ctx context.Context, need []*pkgData) error {
	exports := map[string]string{}
	if imports := importsOf(need); len(imports) > 0 {
		args := []string{"-export", "-json=ImportPath,Export,Error"}
		if e.cfg.Tags != "" {
			args = append(args, "-tags", e.cfg.Tags)
		}
		list, err := e.goList(ctx, append(args, imports...)...)
		if err != nil {
			return err
		}
		for _, p := range list {
			exports[p.ImportPath] = p.Export
		}
	}
	fset := token.NewFileSet()
	gc := e.importer(fset, exports)
	goVersion := langVersion(e.modGo)
	for _, d := range need {
		var files []*ast.File
		var srcs []*instrument.SourceFile
		for _, n := range d.list.GoFiles {
			path := filepath.Join(d.list.Dir, n)
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(fset, path, src, parser.ParseComments)
			if err != nil {
				return err
			}
			files = append(files, f)
			srcs = append(srcs, &instrument.SourceFile{Rel: e.rel(path), Src: src, AST: f})
		}
		info := &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Implicits:  map[ast.Node]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
			Scopes:     map[ast.Node]*types.Scope{},
		}
		var errs []string
		conf := types.Config{
			GoVersion: goVersion,
			Sizes:     types.SizesFor("gc", runtime.GOARCH),
			Importer: importerFunc(func(path string) (*types.Package, error) {
				if m, ok := d.list.ImportMap[path]; ok {
					path = m
				}
				return gc.Import(path)
			}),
			Error: func(err error) { errs = append(errs, err.Error()) },
		}
		pkg, _ := conf.Check(d.list.ImportPath, fset, files, info)
		if len(errs) > 0 {
			e.result.Warnings = append(e.result.Warnings, fmt.Sprintf("%s: not mutated, type checking failed: %s", d.list.ImportPath, errs[0]))
			d.target, d.files = false, nil
			continue
		}
		if err := e.instrumentPkg(d, &instrument.Package{Fset: fset, Types: pkg, Info: info, Files: srcs}); err != nil {
			return err
		}
	}
	return nil
}

// instrumentPkg instruments a type-checked package and writes its overlay files.
func (e *engine) instrumentPkg(d *pkgData, tpkg *instrument.Package) error {
	opts := e.instOptions()
	opts.ProbesOnly = d.probeOnly
	results := instrument.Instrument(tpkg, opts)
	d.files = nil
	for _, r := range results {
		out := overlayFile(r.Rel)
		if err := e.writeCache(out, r.Out); err != nil {
			return err
		}
		d.files = append(d.files, &FileState{Rel: r.Rel, Tag: r.Tag, DeclHash: r.DeclHash, Mutants: r.Mutants, Scopes: r.Scopes, Out: out, result: r})
	}
	return nil
}

// setPkgState records a target package's instrumentation. Its declaration
// hash covers the non-function declarations and the embedded files: a change
// there can change what any of its functions does.
func (e *engine) setPkgState(d *pkgData) {
	var parts []string
	for _, f := range d.files {
		parts = append(parts, f.Rel, f.DeclHash)
	}
	for _, n := range d.list.EmbedFiles {
		r := e.rel(filepath.Join(d.list.Dir, n))
		parts = append(parts, r, e.next.Hashes[r].Hash)
	}
	d.declHash = hashStrings(parts...)
	e.next.Packages[d.list.ImportPath] = &PkgState{InputHash: d.inputHash, Files: d.files, DeclHash: d.declHash}
}

// overlayFile returns where, relative to the cache, the overlay puts the
// replacement of the file rel (relative to the module root). A file outside
// the module root (another module of a go.work workspace) has ".." in rel:
// each becomes ".up", which no package directory can be named (an import
// path element cannot begin with a dot), so that the file stays in the
// overlay directory; relOfOverlay undoes it.
func overlayFile(rel string) string {
	if filepath.IsAbs(rel) { // not under the root's volume
		return path.Join("overlay", ".abs", hashStrings(rel), path.Base(filepath.ToSlash(rel)))
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for i, p := range parts {
		if p == ".." {
			parts[i] = ".up"
		}
	}
	return path.Join(append([]string{"overlay"}, parts...)...)
}

// relOfOverlay returns the file whose replacement is r, relative to the
// overlay directory: overlayFile undone.
func relOfOverlay(r string) string {
	parts := strings.Split(filepath.ToSlash(r), "/")
	for i, p := range parts {
		if p == ".up" {
			parts[i] = ".."
		}
	}
	return strings.Join(parts, "/")
}

// writeCache writes rel, relative to the cache, if its content changed. A
// path that leads out of the cache is an error: gomutator writes nothing
// else.
func (e *engine) writeCache(rel string, b []byte) error {
	p := filepath.Join(e.cache, filepath.FromSlash(rel))
	if r, _ := filepath.Rel(e.cache, p); !filepath.IsLocal(r) { // both absolute: Rel cannot fail
		return fmt.Errorf("%s: not in the cache %s", p, e.cache)
	}
	return writeIfChanged(p, b)
}

func writeIfChanged(path string, b []byte) error {
	if old, err := os.ReadFile(path); err == nil && string(old) == string(b) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

const generatedMain = "zz_gomutator_main_test.go"

// instrumentTests instruments the test files of every tested package and
// computes the tests' hashes.
func (e *engine) instrumentTests() error {
	extFiles := e.externalFiles()
	pkgLinkname, pkgMainStart, pkgFailfast, pkgRunsInner, pkgSharedState, pkgHasVar := e.scanNonTestFiles()
	for _, ip := range e.order {
		d := e.pkgs[ip]
		if !d.tested() {
			continue
		}
		fset := token.NewFileSet()
		d.testFiles = nil
		hasMain := false
		opaqueMain, hidesRun, checksFailfast, runsInner, hasLink, sharedState, hasPkgVar := false, false, false, false, false, false, false
		var testNamedMain [2]bool // a declaration named TestMain that is no TestMain(m *testing.M): in the package, in the external one
		for i, names := range [][]string{d.list.TestGoFiles, d.list.XTestGoFiles} {
			for _, n := range names {
				path := filepath.Join(d.list.Dir, n)
				src, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution|parser.ParseComments)
				if err != nil {
					return err
				}
				r := instrument.InstrumentTestFile(fset, e.rel(path), src, f, e.rtImport)
				d.testFiles = append(d.testFiles, r)
				hasMain = hasMain || r.HasTestMain
				opaqueMain = opaqueMain || r.OpaqueTestMain
				hidesRun = hidesRun || r.HidesRun
				checksFailfast = checksFailfast || r.ChecksFailfast
				runsInner = runsInner || r.RunsInnerTests
				hasLink = hasLink || r.Linkname
				sharedState = sharedState || r.SharedPkgState
				hasPkgVar = hasPkgVar || r.HasPkgVar
				testNamedMain[i] = testNamedMain[i] || namesTestMain(f)
				if r.Out != nil {
					out := overlayFile(r.Rel)
					if err := e.writeCache(out, r.Out); err != nil {
						return err
					}
					e.overlay[path] = filepath.Join(e.cache, out)
				}
			}
		}
		unseenDep := pkgMainStart[ip]
		depFailfast := pkgFailfast[ip]
		depRunsInner := pkgRunsInner[ip]
		depLink := pkgLinkname[ip]
		for _, dep := range e.testDeps[ip] {
			baseDep, _, _ := strings.Cut(dep, " ")
			if pkgMainStart[dep] || pkgMainStart[baseDep] {
				unseenDep = true
			}
			if pkgFailfast[dep] || pkgFailfast[baseDep] {
				depFailfast = true
			}
			if pkgRunsInner[dep] || pkgRunsInner[baseDep] {
				depRunsInner = true
			}
			if pkgLinkname[dep] || pkgLinkname[baseDep] {
				depLink = true
			}
		}
		d.opaqueMain = opaqueMain || hidesRun || unseenDep || runsInner || depRunsInner || checksFailfast || depFailfast || hasLink || depLink
		d.noFailfast = d.opaqueMain
		d.sharedState = sharedState || pkgSharedState[ip]
		d.hasPkgVar = hasPkgVar || pkgHasVar[ip]
		if !hasMain {
			// The package's other files share its package block (and their
			// imports' names may not be declared there).
			for _, n := range slices.Concat(d.list.GoFiles, d.list.CgoFiles) {
				if testNamedMain[0] {
					break
				}
				f, err := parser.ParseFile(fset, filepath.Join(d.list.Dir, n), nil, parser.SkipObjectResolution)
				if err != nil {
					return err
				}
				testNamedMain[0] = namesTestMain(f)
			}
			pkg, ok := testMainPackage(d.list, testNamedMain)
			if !ok {
				return fmt.Errorf("%s: a test named TestMain in both test packages leaves no package for gomutator's TestMain", ip)
			}
			// A name no file of the directory has: the overlay would put it
			// in place of that file.
			path := filepath.Join(d.list.Dir, generatedMain)
			for n := 1; fileExists(path); n++ {
				path = filepath.Join(d.list.Dir, strings.TrimSuffix(generatedMain, "_test.go")+strconv.Itoa(n)+"_test.go")
			}
			out := overlayFile(e.rel(path))
			if err := e.writeCache(out, instrument.GeneratedTestMain(pkg, e.rtImport)); err != nil {
				return err
			}
			e.overlay[path] = filepath.Join(e.cache, out)
		}
		if unseenDep && !hidesRun {
			pkg := d.list.Name
			if len(d.list.TestGoFiles) == 0 {
				pkg = d.list.Name + "_test"
			}
			path := filepath.Join(d.list.Dir, "zz_gomutator_unseen_test.go")
			for n := 1; fileExists(path) || e.overlay[path] != ""; n++ {
				path = filepath.Join(d.list.Dir, "zz_gomutator_unseen"+strconv.Itoa(n)+"_test.go")
			}
			out := overlayFile(e.rel(path))
			src := []byte("package " + pkg + "\n\nimport _gmrt \"" + e.rtImport + "\"\n\nfunc init() { _gmrt.Unseen() }\n")
			if err := e.writeCache(out, src); err != nil {
				return err
			}
			e.overlay[path] = filepath.Join(e.cache, out)
		}
		d.tests = e.testStates(ip, d, extFiles, pkgLinkname)
	}
	return nil
}

// scanNonTestFiles scans normal Go/cgo files of the module's packages and
// all linked non-standard dependencies (including vendor and module-cache
// packages) for //go:linkname directives (which can bind to a test or
// benchmark body without naming it in _test.go), testing.MainStart /
// testing.Main (regardless of import literal spelling), flag/os.Args
// inspection, testing.RunTests/RunExamples calls, and package-level shared
// state.
func (e *engine) scanNonTestFiles() (linkname, mainStart, failfast, runsInner, sharedState, hasPkgVar map[string]bool) {
	linkname, mainStart, failfast, runsInner, sharedState, hasPkgVar = map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	scan := func(ip, dir string, files []string, checkShared bool) {
		if dir == "" {
			linkname[ip] = true
			return
		}
		fset := token.NewFileSet()
		for _, n := range files {
			p := filepath.Join(dir, n)
			src, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			if !failfast[ip] && bytes.Contains(src, []byte("failfast")) {
				failfast[ip] = true
			}
			impFile, err := parser.ParseFile(fset, p, src, parser.ImportsOnly)
			if err != nil {
				continue
			}
			hasTesting, hasOS := false, false
			for _, spec := range impFile.Imports {
				impPath, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					continue
				}
				switch impPath {
				case "flag":
					failfast[ip] = true
				case "testing":
					hasTesting = true
				case "os":
					hasOS = true
					if checkShared {
						sharedState[ip] = true
					}
				case "io/fs", "syscall":
					if checkShared {
						sharedState[ip] = true
					}
				}
			}
			wantLink := !linkname[ip] && (bytes.Contains(src, []byte("//go:linkname ")) || bytes.Contains(src, []byte("//go:linknamestd ")))
			wantMain := !mainStart[ip] && hasTesting && (bytes.Contains(src, []byte("MainStart")) || bytes.Contains(src, []byte("Main")))
			wantInner := !runsInner[ip] && hasTesting && (bytes.Contains(src, []byte("RunTests")) || bytes.Contains(src, []byte("RunExamples")))
			wantArgs := !failfast[ip] && hasOS && bytes.Contains(src, []byte("Args"))
			wantShared := checkShared && (!sharedState[ip] || !hasPkgVar[ip]) && bytes.Contains(src, []byte("var"))
			if !wantLink && !wantMain && !wantInner && !wantArgs && !wantShared {
				continue
			}
			mode := parser.SkipObjectResolution
			if wantLink {
				mode |= parser.ParseComments
			}
			f, err := parser.ParseFile(fset, p, src, mode)
			if err != nil {
				continue
			}
			if wantLink && instrument.HasLinknameDirective(f, src, fset) {
				linkname[ip] = true
			}
			if wantMain && instrument.HasTestingMainStart(f) {
				mainStart[ip] = true
			}
			if wantInner || wantArgs {
				rf, ri := instrument.ObservesTestFlags(f)
				if rf {
					failfast[ip] = true
				}
				if ri {
					runsInner[ip] = true
				}
			}
			if wantShared {
				sh, pv := instrument.HasSharedPkgState(f)
				if sh {
					sharedState[ip] = true
				}
				if pv {
					hasPkgVar[ip] = true
				}
			}
		}
	}
	for ip, d := range e.pkgs {
		scan(ip, d.list.Dir, slices.Concat(d.list.GoFiles, d.list.CgoFiles), true)
	}
	seen := map[string]bool{}
	for _, p := range slices.Concat(e.localDeps, e.nonStdDeps) {
		if seen[p.ImportPath] {
			continue
		}
		seen[p.ImportPath] = true
		scan(p.ImportPath, p.Dir, slices.Concat(p.GoFiles, p.CgoFiles), false)
	}
	return linkname, mainStart, failfast, runsInner, sharedState, hasPkgVar
}

// namesTestMain reports whether file f takes the name TestMain from a
// TestMain gomutator would add to its package: a declaration of the
// package block, or an import's name in the file block, which may not be
// both (an import of a package named so without a name, or with a dot, is
// not looked at).
func namesTestMain(f *ast.File) bool {
	return declares(f, "TestMain") || slices.ContainsFunc(f.Imports, func(spec *ast.ImportSpec) bool {
		return spec.Name != nil && spec.Name.Name == "TestMain"
	})
}

// declares reports whether file f declares name at its top level (not as a
// method).
func declares(f *ast.File, name string) bool {
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == name {
				return true
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					if slices.ContainsFunc(spec.Names, func(id *ast.Ident) bool { return id.Name == name }) {
						return true
					}
				case *ast.TypeSpec:
					if spec.Name.Name == name {
						return true
					}
				}
			}
		}
	}
	return false
}

// fileExists reports whether a file (of any kind) is at path.
func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// testMainPackage returns the package of the generated TestMain: the
// external test package when there are only external tests, so that the
// package is not compiled again for its test binary (with the package itself
// the tests would run the same, built more slowly); the other one when a
// declaration named TestMain that is no TestMain(m *testing.M) (a test
// TestMain(t *testing.T), a variable; testNamedMain: in the package, in the
// external one) takes the name. ok is false when both do.
func testMainPackage(p *listPkg, testNamedMain [2]bool) (pkg string, ok bool) {
	names := [2]string{p.Name, p.Name + "_test"}
	first := 0
	if len(p.TestGoFiles) == 0 {
		first = 1
	}
	for _, i := range []int{first, 1 - first} {
		if !testNamedMain[i] {
			return names[i], true
		}
	}
	return "", false
}

// externalFiles returns the files, with their hashes, of the module's
// packages that no function's hash covers: every file of a package that is
// not instrumented (cgo), and of every package the files besides Go that its
// build compiles or links (assembly, C, headers). They count in the hashes
// of the tests of the binaries that link them.
func (e *engine) externalFiles() map[string][]string {
	ext := map[string][]string{}
	for ip, d := range e.pkgs {
		names := d.list.otherFiles()
		if !d.target {
			names = slices.Concat(d.list.GoFiles, d.list.CgoFiles, d.list.EmbedFiles, names)
		} else if d.declHash != "" {
			ext[ip] = append(ext[ip], "decl:"+ip, d.declHash)
		}
		for _, n := range names {
			r := e.rel(filepath.Join(d.list.Dir, n))
			ext[ip] = append(ext[ip], r, e.next.Hashes[r].Hash)
		}
	}
	return ext
}

// testStates returns the tests of package ip, instrumented, with their
// hashes: a test's own code, with the file it is in (whose imports and
// build line, in the file's support hash, decide what the code means), and
// what all the package's tests share, the support code of the test files
// (helpers, TestMain, and the tests and benchmarks the test files call as
// helpers, or a //go:linkname can bind, each with its file), testdata, the
// files the tests embed, and the files of the packages not instrumented
// linked into the binary (extFiles). A test of the package and one of the
// external package of the same name are one: go test runs both for it.
func (e *engine) testStates(ip string, d *pkgData, extFiles map[string][]string, pkgLinkname map[string]bool) []*TestState {
	var support []string
	bodies, uses := map[string][]string{}, map[string]bool{}
	linkname := pkgLinkname[ip]
	for _, dep := range e.testDeps[ip] {
		baseDep, _, _ := strings.Cut(dep, " ")
		if pkgLinkname[dep] || pkgLinkname[baseDep] {
			linkname = true
			break
		}
	}
	for _, r := range d.testFiles {
		support = append(support, r.Rel, r.SupportHash)
		for name, h := range r.Bodies { // a name of the package and of the external one: both
			bodies[name] = append(bodies[name], r.Rel+" "+h)
		}
		for _, name := range r.Uses {
			uses[name] = true
		}
		linkname = linkname || r.Linkname
	}
	if linkname {
		for name := range bodies {
			uses[name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(uses)) {
		if hs := bodies[name]; hs != nil {
			slices.Sort(hs)
			support = append(append(support, "uses "+name), hs...)
		}
	}
	prefix := e.rel(filepath.Join(d.list.Dir, "testdata")) + "/"
	var td []string
	for rel, fh := range e.next.Hashes {
		if strings.HasPrefix(rel, prefix) {
			td = append(td, rel+" "+fh.Hash)
		}
	}
	sort.Strings(td)
	for _, n := range slices.Concat(d.list.TestEmbedFiles, d.list.XTestEmbedFiles) {
		r := e.rel(filepath.Join(d.list.Dir, n))
		support = append(support, r, e.next.Hashes[r].Hash)
	}
	var ext []string
	for _, dep := range e.testDeps[ip] {
		dep, _, _ = strings.Cut(dep, " ") // "p [p.test]": p built for the tests
		ext = append(ext, extFiles[dep]...)
	}
	supportHash := hashStrings(append(append(support, td...), hashStrings(ext...))...)
	var tests []*TestState
	own := map[string][]string{} // by name: the files and hashes of its declarations
	for _, r := range d.testFiles {
		for _, tf := range r.Tests {
			if own[tf.Name] == nil {
				tests = append(tests, &TestState{Pkg: ip, Name: tf.Name, File: tf.File, Line: tf.Line})
			}
			own[tf.Name] = append(own[tf.Name], tf.File, tf.Hash)
		}
	}
	for _, t := range tests {
		t.Hash = hashStrings(append(own[t.Name], supportHash)...)
	}
	return tests
}

func (e *engine) indexScopes() {
	e.scopeHash = map[string]string{}
	e.scopes = map[string]instrument.Scope{}
	e.fileByRel = map[string]*FileState{}
	for _, ip := range e.order {
		d := e.pkgs[ip]
		for _, f := range d.files {
			e.fileByRel[f.Rel] = f
			for _, s := range f.Scopes {
				e.scopeHash[s.Key] = s.Hash
				e.scopes[s.Key] = s
			}
		}
	}
}

func (e *engine) writeOverlay() error {
	for _, ip := range e.order {
		for _, f := range e.pkgs[ip].files {
			e.overlay[filepath.Join(e.root, filepath.FromSlash(f.Rel))] = filepath.Join(e.cache, f.Out)
		}
	}
	rt := filepath.Join(e.cache, "overlay", rtsrc.PackageName, "rt.go")
	if err := writeIfChanged(rt, []byte(rtsrc.Source())); err != nil {
		return err
	}
	e.overlay[filepath.Join(e.root, rtsrc.PackageName, "rt.go")] = rt
	b, err := json.MarshalIndent(map[string]any{"Replace": e.overlay}, "", " ")
	if err != nil {
		return err
	}
	overlayPath := filepath.Join(e.cache, "overlay.json")
	if err := writeIfChanged(overlayPath, b); err != nil {
		return err
	}
	if _, ok := quoteGoFlag("-overlay=" + overlayPath); !ok {
		tmp := e.overlayForGoFlags()
		if _, ok := quoteGoFlag("-overlay=" + tmp); !ok {
			return fmt.Errorf("overlay path %q cannot be quoted in GOFLAGS (contains whitespace and both single and double quotes)", overlayPath)
		}
		if err := writeIfChanged(tmp, b); err != nil {
			return fmt.Errorf("cache path %q cannot be quoted in GOFLAGS and temp overlay write failed: %w", overlayPath, err)
		}
		e.goFlagsOverlay = tmp
	}
	return nil
}

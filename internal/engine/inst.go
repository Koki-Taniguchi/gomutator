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
	var need, order []*pkgData // to instrument; to read the order of the variables with the test files only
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
		var err error
		if d.declsName, err = declsName(d.list.Dir); err != nil {
			return err
		}
		parts = append(parts, "decls", d.declsName) // a file of the directory that no build here has can change it
		parts = append(parts, "sys", strconv.FormatBool(slices.Contains(d.list.Deps, "syscall")), "probes only", strconv.FormatBool(d.probeOnly),
			"arid", strings.Join(e.cfg.AridCallees, ","), "exclude", strings.Join(e.cfg.ExcludeMutators, ","),
			"noise", strconv.FormatBool(e.cfg.MutateNoise))
		// The package as its own test binary has it, with its test files
		// and the packages they import besides: the order its variables
		// are initialized in there (testInitOrder), and the names of the
		// universe the test files declare for it (hiddenNames). An edit of
		// a test file has these looked at again, not the package
		// instrumented again: only other names do that.
		tparts := []string{hashStrings(parts...)}
		for _, n := range d.list.TestGoFiles {
			tparts = append(tparts, n, e.next.Hashes[e.rel(filepath.Join(d.list.Dir, n))].Hash)
		}
		v := e.variants[ip+" ["+ip+".test]"]
		if v != nil {
			for _, dep := range v.Deps {
				if _, ok := e.pkgs[dep]; ok && !slices.Contains(d.list.Deps, dep) {
					tparts = append(tparts, dep, e.apiHash(dep, api))
				}
			}
			tparts = append(tparts, "test modules", e.modulesHash(v.Deps))
		}
		d.testHash = hashStrings(tparts...)
		old := e.snap.Packages[ip]
		same := old != nil && old.TestHash == d.testHash
		if same {
			d.hidden = old.Hidden
		} else if d.hidden, err = hiddenNames(d.list); err != nil {
			return err
		}
		d.inputHash = hashStrings(append(parts, "hidden", strings.Join(d.hidden, ","))...)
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
				d.files, d.initHash, d.hiddenUsed = old.Files, old.InitHash, old.HiddenUsed
				if same {
					d.testInitHash = old.TestInitHash
				} else if v != nil && len(d.list.TestGoFiles) > 0 {
					order = append(order, d)
				}
				continue
			}
		}
		need = append(need, d)
	}
	if len(need) > 0 {
		e.logf("instrumenting %d of %d packages", len(need), e.targetCount())
	}
	if len(need)+len(order) > 0 {
		if err := e.instrumentPkgs(ctx, need, order); err != nil {
			return err
		}
	}
	for _, ip := range e.order {
		d := e.pkgs[ip]
		if d.target {
			if len(d.hiddenUsed) > 0 {
				e.result.Warnings = append(e.result.Warnings, fmt.Sprintf("%s: its test files declare %s: the functions and variables whose code uses it are not mutated", ip, strings.Join(d.hiddenUsed, ", ")))
			}
			e.setPkgState(d)
		}
	}
	if err := e.instrumentTests(); err != nil {
		return err
	}
	if err := e.sysCommands(ctx); err != nil {
		return err
	}
	e.indexScopes()
	if err := e.writeOverlay(); err != nil {
		return err
	}
	return e.ownEmbedded(ctx)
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
func importsOf(pkgs []*listPkg) []string {
	imports := map[string]struct{}{}
	for _, p := range pkgs {
		for _, imp := range p.Imports {
			if m, ok := p.ImportMap[imp]; ok {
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
// is checked. A package that does not type-check is not mutated. Those of
// order keep their instrumentation: only the order their variables are
// initialized in with their test files is read again (testInitOrder).
func (e *engine) instrumentPkgs(ctx context.Context, need, order []*pkgData) error {
	exports := map[string]string{}
	lists := make([]*listPkg, 0, 2*(len(need)+len(order)))
	for _, d := range slices.Concat(need, order) {
		lists = append(lists, d.list)
		if v := e.variants[d.list.ImportPath+" ["+d.list.ImportPath+".test]"]; v != nil {
			lists = append(lists, v) // with its test files' imports
		}
	}
	if imports := importsOf(lists); len(imports) > 0 {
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
	for _, d := range order {
		var err error
		if d.testInitHash, err = e.testInitOrder(d, e.variants[d.list.ImportPath+" ["+d.list.ImportPath+".test]"], fset, gc, goVersion, nil, nil); err != nil {
			return err
		}
	}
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
		// The package is instrumented as its files alone mean it; its test
		// binary compiles them with the test files, where a name of the
		// universe that a test file declares for the package is another
		// thing: in the code the instrumentation adds, and in the package's
		// own, which the instrumentation read as Go declares the name.
		if i := slices.IndexFunc(d.hidden, instrument.MayEmit); i >= 0 {
			e.result.Warnings = append(e.result.Warnings, fmt.Sprintf("%s: not mutated: its test files declare %s, which the instrumentation uses as Go declares it", d.list.ImportPath, d.hidden[i]))
			d.target, d.files = false, nil
			continue
		}
		tpkg := &instrument.Package{Fset: fset, Types: pkg, Info: info, Files: srcs}
		d.hiddenUsed = nil
		if len(d.hidden) > 0 {
			tpkg.Hidden = map[string]bool{}
			for _, name := range d.hidden {
				tpkg.Hidden[name] = true
			}
			// Those the package's files, type-checked without the test
			// files (info), use as Go declares them: a test file's own len
			// in a package that calls none leaves nothing out.
			used := map[string]bool{}
			for id, obj := range info.Uses {
				if tpkg.Hidden[id.Name] && obj.Parent() == types.Universe {
					used[id.Name] = true
				}
			}
			d.hiddenUsed = slices.Sorted(maps.Keys(used))
		}
		d.testInitHash = ""
		if v := e.variants[d.list.ImportPath+" ["+d.list.ImportPath+".test]"]; v != nil && len(d.list.TestGoFiles) > 0 {
			var err error
			if d.testInitHash, err = e.testInitOrder(d, v, fset, gc, goVersion, files, srcs); err != nil {
				return err
			}
		}
		if err := e.instrumentPkg(d, tpkg); err != nil {
			return err
		}
	}
	return nil
}

// hiddenNames returns the names of the universe scope that the test files
// of the package itself (not of its external test package) declare at
// package level: in the package's test binary they are the test files'.
func hiddenNames(p *listPkg) ([]string, error) {
	declared := map[string]bool{}
	fset := token.NewFileSet()
	for _, n := range p.TestGoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(p.Dir, n), nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range f.Decls {
			var names []*ast.Ident
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					names = append(names, decl.Name)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.ValueSpec:
						names = append(names, spec.Names...)
					case *ast.TypeSpec:
						names = append(names, spec.Name)
					}
				}
			}
			for _, id := range names {
				if types.Universe.Lookup(id.Name) != nil {
					declared[id.Name] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(declared)), nil
}

// testInitOrder hashes the order in which the variables of package d are
// initialized in its own test binary, which builds the package with its
// test files (v, its row of go list -test): instrument.InitOrderHash of
// the files together. A method or a name a test file declares changes what
// the package's other files refer to (T{}.Load() is the method of an
// embedded type until a test file declares (T).Load; len is the built-in
// until one declares len), and so the order there, with an edit of a
// function no test enters and the order of the package as other binaries
// have it, of its files alone, as it was. files and srcs are the package's
// files, parsed.
//
// Where the files do not type-check together here, the hash is of the
// package's files as they are: any edit of them counts.
func (e *engine) testInitOrder(d *pkgData, v *listPkg, fset *token.FileSet, gc types.Importer, goVersion string, files []*ast.File, srcs []*instrument.SourceFile) (string, error) {
	whole := func() (string, error) {
		parts := []string{"files"}
		for _, n := range d.list.GoFiles {
			parts = append(parts, n, e.next.Hashes[e.rel(filepath.Join(d.list.Dir, n))].Hash)
		}
		return hashStrings(parts...), nil
	}
	files, srcs = slices.Clone(files), slices.Clone(srcs)
	names := d.list.TestGoFiles
	if files == nil {
		names = slices.Concat(d.list.GoFiles, names)
	}
	for _, n := range names {
		path := filepath.Join(d.list.Dir, n)
		src, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return whole()
		}
		files = append(files, f)
		srcs = append(srcs, &instrument.SourceFile{Rel: e.rel(path), Src: src, AST: f})
	}
	failed := false
	info := &types.Info{}
	conf := types.Config{
		GoVersion: goVersion,
		Sizes:     types.SizesFor("gc", runtime.GOARCH),
		Importer: importerFunc(func(path string) (*types.Package, error) {
			if m, ok := v.ImportMap[path]; ok {
				path = m
			}
			return gc.Import(path)
		}),
		Error: func(error) { failed = true },
	}
	pkg, _ := conf.Check(d.list.ImportPath, fset, files, info)
	if failed {
		return whole()
	}
	return instrument.InitOrderHash(&instrument.Package{Fset: fset, Types: pkg, Info: info, Files: srcs}), nil
}

// instrumentPkg instruments a type-checked package and writes its overlay files.
func (e *engine) instrumentPkg(d *pkgData, tpkg *instrument.Package) error {
	opts := e.instOptions()
	opts.ProbesOnly = d.probeOnly
	opts.Sys = givesSys(d.list)
	results, decls, sys := instrument.Instrument(tpkg, opts)
	d.files, d.initHash = nil, instrument.InitOrderHash(tpkg)
	for _, r := range results {
		out := overlayFile(r.Rel)
		if err := e.writeCache(out, r.Out); err != nil {
			return err
		}
		d.files = append(d.files, &FileState{Rel: r.Rel, Tag: r.Tag, DeclHash: r.DeclHash, Mutants: r.Mutants, Scopes: r.Scopes, Out: out, result: r})
	}
	// The files' variables, and the call of Sys: files the overlay adds to
	// the package, with no mutants and no source.
	for name, src := range map[string][]byte{d.declsName: decls, sysName(d.declsName): sys} {
		if src == nil {
			continue
		}
		rel := e.rel(filepath.Join(d.list.Dir, name))
		out := overlayFile(rel)
		if err := e.writeCache(out, src); err != nil {
			return err
		}
		d.files = append(d.files, &FileState{Rel: rel, Out: out, result: &instrument.FileResult{Rel: rel}})
	}
	slices.SortFunc(d.files, func(a, b *FileState) int { return strings.Compare(a.Rel, b.Rel) })
	return nil
}

// sysName names, from the name of the file of a package's files' variables
// (declsName), the file of the call that gives the runtime the system
// calls: right after it, before every Go file of the directory too ("." is
// before "_"), and with no system's name at its end.
func sysName(decls string) string {
	return strings.TrimSuffix(decls, ".go") + "_sys.go"
}

// declsName names the file of the variables of a package's instrumented
// files (instrument.Instrument): before every Go file of the directory dir,
// those a build leaves out too (another system's, another tag's). The go
// command gives the compiler a package's files sorted by name, so the file
// is the package's first in every build, and its variables the first
// declared: a build for another system, which has other files of the
// package, has them too.
//
// The go command takes no file whose name starts with an ASCII character
// that is neither a letter nor a digit, and does not see one whose name
// starts with "_" or "." (cmd/go/internal/load, go/build): the least name
// starts with "0", and only a name that starts with "0" can sort before one
// that does. The name is "0", one "!" more than any of those has there, and
// "gomutator.go".
func declsName(dir string) (string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	n := 1
	for _, de := range ents {
		name := de.Name()
		if !strings.HasSuffix(name, ".go") || name[0] != '0' {
			continue
		}
		rest := strings.TrimLeft(name[1:], "!")
		if rest[0] < '!' { // a space, a control character
			return "", fmt.Errorf("%s: no file name sorts before %q with a character the go command takes: gomutator's file would not be the package's first", dir, name)
		}
		n = max(n, len(name)-len(rest))
	}
	return "0" + strings.Repeat("!", n) + "gomutator.go", nil
}

// setPkgState records a target package's instrumentation. Its declaration
// hash covers the declarations without the functions' bodies, the embedded
// files and the order its variables are initialized in, alone and with its
// test files (testInitOrder): a change there can
// change what any of its functions does, or what code that enters none of
// them sees (a method set, the state initialization left).
func (e *engine) setPkgState(d *pkgData) {
	var parts []string
	for _, f := range d.files {
		parts = append(parts, f.Rel, f.DeclHash)
	}
	for _, n := range d.list.EmbedFiles {
		r := e.rel(filepath.Join(d.list.Dir, n))
		parts = append(parts, r, e.next.Hashes[r].Hash)
	}
	parts = append(parts, "init order", d.initHash)
	if d.testInitHash != "" {
		parts = append(parts, "init order with the test files", d.testInitHash)
	}
	d.declHash = hashStrings(parts...)
	e.next.Packages[d.list.ImportPath] = &PkgState{InputHash: d.inputHash, Files: d.files, DeclHash: d.declHash, InitHash: d.initHash,
		TestHash: d.testHash, TestInitHash: d.testInitHash, Hidden: d.hidden, HiddenUsed: d.hiddenUsed}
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
			baseDep := e.rowPkg(dep)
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
		d.readsFlags = checksFailfast || depFailfast
		d.sharedState = sharedState || pkgSharedState[ip]
		d.hasPkgVar = hasPkgVar || pkgHasVar[ip]
		// What gomutator adds to the tests goes into the test package that
		// imports the host (placeHost): the external one, which only the
		// test binary's main imports, where one can be made or imports
		// already, directly or not, what is added; else the package's own.
		host := d.host
		for name, src := range rtsrc.HostFiles(e.rtImport) {
			if err := e.writeCache(path.Join(hostCache, name), []byte(src)); err != nil {
				return err
			}
			e.overlay[filepath.Join(host.dir, name)] = filepath.Join(e.cache, hostCache, name)
		}
		if err := e.addTestFile(d, "zz_gomutator_host", []byte("package "+host.pkg+"\n\nimport _ \""+host.path+"\"\n")); err != nil {
			return err
		}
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
			pkg, ok := testMainPackage(d.list, e.variantDeps[ip+" ["+ip+".test]"], e.variantDeps[ip+"_test ["+ip+".test]"], testNamedMain, host.newExt)
			if !ok {
				return fmt.Errorf("%s: no test package for the TestMain gomutator adds, which imports os and testing: the external test package must import both already, directly or not (examples alone import fmt, not testing), or be new; else the package's tests must (a test file with a test does); and a declaration named TestMain that is no TestMain(m *testing.M) takes the name in its package. An import a package lacked would change the order in which the packages are initialized", ip)
			}
			src := instrument.GeneratedTestMain(pkg, e.rtImport)
			if x := otherTestMains(d.list); x != nil {
				src = slices.Concat([]byte("//go:build "+x.String()+"\n\n"), src)
			}
			if err := e.addTestFile(d, strings.TrimSuffix(generatedMain, "_test.go"), src); err != nil {
				return err
			}
		}
		if unseenDep && !hidesRun {
			// In the test package that imports the host, which gives it
			// something to initialize if nothing else does: an init in a
			// package without any would have its importers wait for it.
			if err := e.addTestFile(d, "zz_gomutator_unseen", []byte("package "+host.pkg+"\n\nimport _gmrt \""+e.rtImport+"\"\n\nfunc init() { _gmrt.Unseen() }\n")); err != nil {
				return err
			}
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

// hostDirName is the directory of the host in a tested package's (beside
// it, the name is followed by "_" and the package's directory: placeHost):
// the go command leaves a directory whose name begins with an underscore
// out of ./..., and imports a package in it by its path.
const hostDirName = "_" + rtsrc.HostName

// hostCache is where, relative to the cache, the host's files are: one copy
// for the directories of all the tested packages, in a directory no file of
// a package maps to (overlayFile).
const hostCache = "overlay/.host"

// addTestFile adds a test file with the content src to the tested package d
// through the overlay, named base and "_test.go", or with a number where a
// file of the directory or of the overlay has the name: the overlay would
// put it in place of that file.
func (e *engine) addTestFile(d *pkgData, base string, src []byte) error {
	path := filepath.Join(d.list.Dir, base+"_test.go")
	for n := 1; fileExists(path) || e.overlay[path] != ""; n++ {
		path = filepath.Join(d.list.Dir, base+strconv.Itoa(n)+"_test.go")
	}
	out := overlayFile(e.rel(path))
	if err := e.writeCache(out, src); err != nil {
		return err
	}
	e.overlay[path] = filepath.Join(e.cache, out)
	return nil
}

// testMainPackage returns the package of the generated TestMain, which
// imports os and testing: the external test package, if it is new (newExt:
// the package has none and gomutator makes one, which only the test
// binary's main imports) or has files and imports them already, directly or
// not (xdeps); else the package's tests, if there are some and they do
// (deps). An import the package lacked would have it wait for packages it
// was initialized before. Not where a declaration named TestMain that is no
// TestMain(m *testing.M) (a test TestMain(t *testing.T), a variable; named:
// in the package, in the external one) takes the name. ok is false when
// none is left.
func testMainPackage(p *listPkg, deps, xdeps []string, named [2]bool, newExt bool) (pkg string, ok bool) {
	need := []string{"os", "testing"}
	if !named[1] && (newExt || len(p.XTestGoFiles) > 0 && containsAll(xdeps, need)) {
		return p.Name + "_test", true
	}
	if !named[0] && len(p.TestGoFiles) > 0 && containsAll(deps, need) {
		return p.Name, true
	}
	return "", false
}

// containsAll reports whether deps, a package's imports (direct or not),
// has all of need.
func containsAll(deps, need []string) bool {
	return !slices.ContainsFunc(need, func(n string) bool { return !slices.Contains(deps, n) })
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
		baseDep := e.rowPkg(dep)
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
		ext = append(ext, extFiles[e.rowPkg(dep)]...) // "p [p.test]": p built for the tests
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

// givesSys reports whether package p can give the runtime the system calls
// (Sys) with the initialization order kept: syscall is among its
// dependencies, so the import it gets is of a package it waits for already;
// or it is a command without tests — package main, the last initialized of
// the only binary that links it (a test binary would link it before others).
func givesSys(p *listPkg) bool {
	return slices.Contains(p.Deps, "syscall") || p.Name == "main" && len(p.TestGoFiles) == 0 && len(p.XTestGoFiles) == 0
}

// sysCommands gives the module's commands that are not instrumented a file
// with the call of Sys, through the overlay: a test can build one that links
// only instrumented packages without the call, which then could neither
// record what it reaches nor say that it ran. Only where that can happen
// (quiet, and a binary whose code may start a process: commands), and
// where the call keeps the command's initialization order (givesSys). The
// file is the command's first (sysName): the call comes before the
// command's own variables, whose initialization may run instrumented code
// and end the process. A command go list ./... does not name (in testdata,
// or one a test writes) stays without, as does one with tests that does
// not import syscall, and every command where no code is seen to start a
// process: the tests that start one run for the mutants it may reach
// (partialTests).
func (e *engine) sysCommands(ctx context.Context) error {
	if !e.quiet || !slices.ContainsFunc(e.order, func(ip string) bool { return e.pkgs[ip].commands }) {
		return nil
	}
	args := []string{"-json=ImportPath,Name,Dir,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,Deps,Module"}
	if e.cfg.Tags != "" {
		args = append(args, "-tags", e.cfg.Tags)
	}
	list, err := e.goList(ctx, append(args, "./...")...)
	if err != nil {
		return err
	}
	for _, p := range list {
		// A command whose Go files all import "C" has them in CgoFiles.
		if d := e.pkgs[p.ImportPath]; p.Name != "main" || len(p.GoFiles)+len(p.CgoFiles) == 0 || p.Module == nil || !p.Module.Main || d != nil && d.target || !givesSys(p) {
			continue
		}
		decls, err := declsName(p.Dir)
		if err != nil {
			return err
		}
		path := filepath.Join(p.Dir, sysName(decls))
		out := overlayFile(e.rel(path))
		if err := e.writeCache(out, instrument.SysFile(e.rtImport)); err != nil {
			return err
		}
		e.overlay[path] = filepath.Join(e.cache, out)
	}
	return nil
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

package instrument

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Parts of this file are adapted from the Go source
// (cmd/go/internal/load): Copyright 2009 The Go Authors, under the BSD-style
// license in the NOTICE file.

// TestFunc is a test, fuzz target or example found in a test file.
type TestFunc struct {
	Name string `json:"name"`
	File string `json:"file"`
	Line int    `json:"line"`
	Hash string `json:"hash"`
}

// TestFileResult is the instrumentation of one _test.go file.
type TestFileResult struct {
	Rel         string
	Out         []byte // nil when the file needs no change
	Tests       []TestFunc
	HasTestMain bool
	// SupportHash hashes everything but the tests' own functions: helpers,
	// TestMain, types and variables. Benchmarks are left out (never run).
	SupportHash string
	// Bodies hashes, by name, the functions the support hash leaves out:
	// tests, benchmarks, fuzz targets, examples. Uses are the names of such
	// functions the file uses besides their declarations: a test that calls
	// another, or a benchmark, as a helper (BenchmarkHelper(nil)) depends on
	// its body, which the engine adds to the support of the package's tests.
	// A name the file declares in a function (a variable BenchmarkHelper)
	// is no use of the package's.
	Bodies map[string]string
	Uses   []string
	// Linkname: the file has a //go:linkname directive, which can bind a
	// name to any of the package's functions without naming it in code
	// (Uses cannot see it): the engine takes all the bodies as used.
	Linkname bool
	// HidesRun: the file may call m.Run() where Ran does not see it (Unseen).
	HidesRun bool
	// OpaqueTestMain: the file defines a TestMain(m *testing.M) that does not
	// simply end with os.Exit(m.Run()), so it may hide failures or depend on
	// tests running without -test.failfast.
	OpaqueTestMain bool
	// ChecksFailfast: the file may observe test flags such as -test.failfast
	// or -test.run (imports "flag", references os.Args, or mentions "failfast").
	ChecksFailfast bool
	// RunsInnerTests: the file calls testing.RunTests or testing.RunExamples,
	// whose inner tests are filtered by -test.run.
	RunsInnerTests bool
	// SharedPkgState: the file declares a package-level var or imports os,
	// io/fs, or syscall, so subset dry runs may miss state set by earlier tests.
	SharedPkgState bool
	// HasPkgVar: the file declares a non-blank package-level var, indicating
	// tests in the package can share mutable in-process state across order.
	HasPkgVar bool
}

// insertion replaces src[at:end] (nothing when end is at) with text.
type insertion struct {
	at, end int
	text    string
}

// InstrumentTestFile makes the file's tests report to the runtime which test
// is running: Enter(t) at the start of every function taking a *testing.T or
// *testing.F (named if it has no name or is _), again after t.Parallel()
// (with Pause before it; t.Parallel as a value, and the method expression,
// through the runtime's ParFunc and ParMethod), EnterName at the start of
// examples.
// The dry run's records are written when TestMain ends, so that they hold
// what its code after m.Run() reached: a deferred Flush for a TestMain that
// returns to the binary's main, and the code of every os.Exit the file
// calls wrapped in the runtime's Exiting, which writes them. Every m.Run()
// it calls is wrapped in Ran, which writes the records so far, for a
// TestMain that ends another way (exits); a file that may call it unseen
// calls Unseen as the binary starts (hidesRun). It needs no type
// information. The names it makes up (the runtime's import, a parameter)
// start as no identifier of the file does, and none of taken: the
// identifiers of the other files of its package, in any build (Prefix).
func InstrumentTestFile(fset *token.FileSet, rel string, src []byte, f *ast.File, rtImport string, taken []string) *TestFileResult {
	tf := fset.File(f.Pos())
	off := func(p token.Pos) int { return tf.Offset(p) }
	res := &TestFileResult{Rel: rel}
	testingNames := map[string]bool{} // testing can be imported twice: under two names, or with a dot
	osNames := map[string]bool{}      // os can be imported twice: by a name, with a dot
	for _, spec := range f.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		name := path.Base(p)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch p {
		case "testing":
			testingNames[name] = true
		case "os":
			osNames[name] = true
		}
	}
	decls := declsOf(f, src, off)
	tt := testingTypesOf(f, testingNames, decls, off)
	pfx := generatedPrefix(f, taken) // once: it walks the whole file
	rt := pfx + "rt"
	var ins []insertion
	add := func(at int, text string) {
		ins = append(ins, insertion{at: at, end: at, text: text})
	}
	// tParam returns the name of ft's *testing.T or *testing.F parameter
	// for Enter, naming it when it has none or is _ (and the other
	// parameters, which Go has all named or none): a test that recovers an
	// os.Exit(0) is in a test all the same. A test or fuzz target (top) has
	// one, however it is spelled.
	tParam := func(ft *ast.FuncType, top bool) string {
		for _, field := range ft.Params.List {
			if k := tt.ptr(field.Type); !top && k != "T" && k != "F" {
				continue
			}
			name := pfx + "t"
			if len(field.Names) == 0 {
				for _, p := range ft.Params.List {
					if p == field {
						add(off(p.Type.Pos()), name+" ")
					} else {
						add(off(p.Type.Pos()), "_ ")
					}
				}
				return name
			}
			for _, n := range field.Names {
				if n.Name != "_" {
					return n.Name
				}
			}
			ins = append(ins, insertion{at: off(field.Names[0].Pos()), end: off(field.Names[0].End()), text: name})
			return name
		}
		return ""
	}
	support := sha256.New()
	support.Write([]byte(f.Name.Name))
	support.Write([]byte(directivesHash(f, src)))
	res.Bodies = map[string]string{}
	declared := map[*ast.Ident]bool{}
	paused := map[*ast.SelectorExpr]bool{} // the t.Parallel of the statements t.Parallel(), which get Pause and Enter around them
	var testMainDecl *ast.FuncDecl
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			support.Write([]byte(tokenHash(src[off(d.Pos()):off(d.End())])))
			continue
		}
		declared[fd.Name] = true
		kind := testKind(fd)
		switch kind {
		case "test", "fuzz", "example":
			h := tokenHash(src[off(fd.Pos()):off(fd.End())])
			if kind == "example" {
				h = exampleHash(h, fd, f.Comments)
			}
			res.Tests = append(res.Tests, TestFunc{
				Name: fd.Name.Name, File: rel, Line: tf.PositionFor(fd.Pos(), false).Line,
				Hash: h,
			})
			res.Bodies[fd.Name.Name] = h
		case "bench":
			res.Bodies[fd.Name.Name] = tokenHash(src[off(fd.Pos()):off(fd.End())])
		default:
			support.Write([]byte(tokenHash(src[off(fd.Pos()):off(fd.End())])))
		}
		if fd.Body == nil {
			continue
		}
		if kind == "example" {
			add(off(fd.Body.Lbrace)+1, rt+".EnterName(\""+fd.Name.Name+"\"); ")
		}
		if fd.Recv == nil && fd.Name.Name == "TestMain" && kind != "test" { // TestMain(t *testing.T) is a test
			res.HasTestMain = true
			testMainDecl = fd
			// Only as the binary's main returns from it: the tests' code can
			// call TestMain as a function (TestMain(nil)).
			text := "defer " + rt + ".Flush(" + rt + ".Driver()); "
			if m := tParam(fd.Type, true); m != "" { // its *testing.M, which holds the test log
				text = rt + ".Main(" + m + ", " + rt + ".Driver()); " + text
			}
			add(off(fd.Body.Lbrace)+1, text)
		}
		// The functions testing calls with a *testing.T, a test's and a
		// literal given to t.Run, also recover a panic in them (Recover).
		subtests := map[*ast.FuncLit]bool{}
		ast.Inspect(fd, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if name := tParam(n.Type, kind == "test" || kind == "fuzz"); name != "" {
					text := rt + ".Enter(" + name + "); "
					if kind == "test" {
						text += "defer " + rt + ".Recover(" + name + ", " + rt + ".Runner()); "
					}
					add(off(n.Body.Lbrace)+1, text)
				}
			case *ast.CallExpr:
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Run" && len(n.Args) == 2 {
					if lit, ok := ast.Unparen(n.Args[1]).(*ast.FuncLit); ok { // t.Run("s", (func(t *testing.T) {...}))
						subtests[lit] = true
					}
				}
			case *ast.FuncLit:
				if name := tParam(n.Type, false); name != "" {
					text := rt + ".Enter(" + name + "); "
					if subtests[n] && tt.ptr(n.Type.Params.List[0].Type) == "T" {
						text += "defer " + rt + ".Recover(" + name + ", " + rt + ".Runner()); "
					}
					add(off(n.Body.Lbrace)+1, text)
				}
			case *ast.ExprStmt:
				call, ok := n.X.(*ast.CallExpr)
				if !ok || len(call.Args) != 0 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Parallel" {
					return true
				}
				// A name the file declares: an import's (par.Parallel())
				// is no value to give the runtime.
				if x, ok := sel.X.(*ast.Ident); ok && decls[off(x.Pos())] != nil {
					add(off(n.Pos()), rt+".Pause("+x.Name+"); ")
					add(off(n.End()), "; "+rt+".Enter("+x.Name+")")
					paused[sel] = true
				}
			}
			return true
		})
	}
	// os.Exit and the Run method of a *testing.M (mRun), after the Enter and
	// Flush at the start of a body, which go first where they meet. Called
	// at once, the code is wrapped (os.Exit(Exiting(c)), Ran(m.Run())); the
	// call of a defer or go statement, which runs later than the statement,
	// gets the function wrapped (ExitFunc(os.Exit)(c), RunFunc(m.Run)()), a
	// value no code sees. The runtime's wrappers name no type in the file,
	// which can declare its own int. Anywhere else the function is left as
	// it is, which code can see (runtime.FuncForPC, a comparison): an
	// os.Exit through such a value skips Exiting, and the records are then
	// not final, as when a helper outside the test files exits; an m.Run()
	// that Ran cannot see makes the file call Unseen (hidesRun). os.Exit is
	// Exit too under a dot import of os, where no declaration of the file is
	// named so (another's would clash with the import).
	osExit := func(sel *ast.SelectorExpr) bool {
		x, ok := sel.X.(*ast.Ident)
		return ok && osNames[x.Name] && sel.Sel.Name == "Exit" && decls[off(x.Pos())] == nil
	}
	dotExit := func(id *ast.Ident) bool {
		return osNames["."] && id.Name == "Exit" && decls[off(id.Pos())] == nil
	}
	later := map[*ast.CallExpr]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.DeferStmt:
			later[n.Call] = true
		case *ast.GoStmt:
			later[n.Call] = true
		case *ast.CallExpr:
			fun := ast.Unparen(n.Fun)
			// Only wrap t.Parallel / (*testing.T).Parallel at direct call sites
			// (e.g. defer t.Parallel(), (*testing.T).Parallel(t)) where no code
			// can inspect the function value via reflect / runtime.FuncForPC
			// (Codex review 25, 7).
			if sel, ok := fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Parallel" && !paused[sel] {
				if p, ok := sel.X.(*ast.ParenExpr); ok && tt.ptr(p.X) == "T" && len(n.Args) == 1 {
					add(off(sel.Pos()), rt+".ParMethod(")
					add(off(sel.End()), ")")
				} else if x, ok := sel.X.(*ast.Ident); ok && isT(x, tt) && len(n.Args) == 0 {
					add(off(sel.Pos()), rt+".ParFunc(")
					add(off(sel.End()), ", "+x.Name+")")
				}
			}
			exit, run := false, ""
			switch fun := fun.(type) {
			case *ast.Ident:
				exit = dotExit(fun) && len(n.Args) == 1
			case *ast.SelectorExpr:
				exit = osExit(fun) && len(n.Args) == 1
				run = mRun(fun, tt)
			}
			switch {
			case later[n] && exit:
				add(off(fun.Pos()), rt+".ExitFunc(")
				add(off(fun.End()), ")")
			case later[n] && run == "value":
				add(off(fun.Pos()), rt+".RunFunc(")
				add(off(fun.End()), ")")
			case later[n] && run == "method": // (*testing.M).Run
				add(off(fun.Pos()), rt+".RunMethod(")
				add(off(fun.End()), ")")
			case exit:
				add(off(n.Args[0].Pos()), rt+".Exiting(")
				add(off(n.Args[0].End()), ")")
			case run != "":
				add(off(n.Pos()), rt+".Ran(")
				add(off(n.End()), ")")
			}
		}
		return true
	})
	if hidesRun(f, tt) {
		res.HidesRun = true
		add(len(src), "\n\nfunc init() { "+rt+".Unseen() }\n")
	}
	if testMainDecl != nil && !simpleTestMain(testMainDecl, osExit, dotExit, tt) {
		res.OpaqueTestMain = true
	}
	res.ChecksFailfast, res.RunsInnerTests = ObservesTestFlags(f)
	res.SharedPkgState, res.HasPkgVar = HasSharedPkgState(f)
	res.SupportHash = hex.EncodeToString(support.Sum(nil)[:8])
	// The names of tests, benchmarks, fuzz targets and examples the file
	// uses (of this file or another): not where they are declared, nor a
	// name the file declares in a function, which hides the package's
	// (decls: a top-level function or declaration of the file, or none it
	// shows, is the package's, or another file's).
	topLevel := map[any]bool{}
	for _, d := range f.Decls {
		if gd, ok := d.(*ast.GenDecl); ok {
			for _, spec := range gd.Specs {
				topLevel[spec] = true
			}
		}
	}
	uses := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || declared[id] || !testPrefix(id.Name) {
			return true
		}
		switch d := decls[off(id.Pos())].(type) {
		case nil, *ast.FuncDecl:
		case *ast.ValueSpec, *ast.TypeSpec:
			if !topLevel[d] {
				return true
			}
		default: // a parameter, a :=, a label, a range variable
			return true
		}
		uses[id.Name] = true
		return true
	})
	res.Uses = slices.Sorted(maps.Keys(uses))
	res.Linkname = HasLinknameDirective(f, src, fset)
	if len(ins) == 0 {
		return res
	}
	// In the order of the source; at one place, in the order added (the
	// outer call's text first). Nothing is inserted within what is replaced.
	sort.SliceStable(ins, func(i, j int) bool { return ins[i].at < ins[j].at })
	var b strings.Builder
	pos := off(f.Name.End())
	b.Write(src[:pos])
	b.WriteString("; import " + rt + " \"" + rtImport + "\"")
	for _, in := range ins {
		b.Write(src[pos:in.at])
		b.WriteString(in.text)
		pos = in.end
	}
	b.Write(src[pos:])
	res.Out = []byte(b.String())
	return res
}

// declsOf returns, by their offset, the declarations of f (an *ast.Field
// for a parameter, an *ast.AssignStmt for :=, an *ast.TypeSpec, ...) that its
// identifiers refer to among the file's own, by the parser's resolution in a
// parse of src of its own (f has none; go/types would need the package):
// otherDecl for one f does not show so (a label, a range variable). An
// import's name refers to none, nor does a name of another file.
func declsOf(f *ast.File, src []byte, off func(token.Pos) int) map[int]any {
	byName := map[int]ast.Node{} // f's declarations by the offsets of their names
	ast.Inspect(f, func(n ast.Node) bool {
		var names []*ast.Ident
		switch d := n.(type) {
		case *ast.Field:
			names = d.Names
		case *ast.ValueSpec:
			names = d.Names
		case *ast.TypeSpec:
			names = []*ast.Ident{d.Name}
		case *ast.FuncDecl:
			names = []*ast.Ident{d.Name}
		case *ast.AssignStmt:
			if d.Tok == token.DEFINE {
				for _, l := range d.Lhs {
					if id, ok := l.(*ast.Ident); ok {
						names = append(names, id)
					}
				}
			}
		}
		for _, id := range names {
			byName[off(id.Pos())] = n
		}
		return true
	})
	fset := token.NewFileSet()
	rf, _ := parser.ParseFile(fset, "", src, 0)
	out := map[int]any{}
	ast.Inspect(rf, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Obj != nil { //nolint:staticcheck // see above
			var d any = otherDecl{}
			if n := byName[fset.Position(id.Obj.Pos()).Offset]; n != nil { //nolint:staticcheck // see above
				d = n
			}
			out[fset.Position(id.Pos()).Offset] = d
		}
		return true
	})
	return out
}

// otherDecl is a declaration declsOf does not show.
type otherDecl struct{}

// HasLinknameDirective reports whether file f has a //go:linkname compiler
// directive (at column 1 in the raw source, followed by space or tab, so
// //go:linknamespace and CR-split comments do not match).
func HasLinknameDirective(f *ast.File, src []byte, fset *token.FileSet) bool {
	tf := fset.File(f.Pos())
	for _, g := range f.Comments {
		for _, cm := range g.List {
			if IsLinknameDirective(src, tf.Offset(cm.Pos()), tf.Offset(cm.End())) {
				return true
			}
		}
	}
	return false
}

// IsLinknameDirective reports whether src[off:end] is a //go:linkname (or
// //go:linknamestd) compiler directive as Go's compiler parses it
// (cmd/compile/internal/noder/noder.go): preceded only by spaces or tabs on
// its line, followed by an ASCII space.
func IsLinknameDirective(src []byte, off, end int) bool {
	if off < 0 || end > len(src) || end <= off {
		return false
	}
	// Match Go's cmd/compile/internal/syntax/scanner.go: leading spaces, tabs,
	// and carriage returns (plus a UTF-8 BOM at offset 0) may precede // on
	// the directive's line, and the keyword must be followed by an ASCII space.
	start := 0
	if len(src) >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF {
		start = 3
	}
	for i := off - 1; i >= start && src[i] != '\n'; i-- {
		if src[i] != ' ' && src[i] != '\t' && src[i] != '\r' {
			return false
		}
	}
	raw := string(src[off:end])
	return strings.HasPrefix(raw, "//go:linkname ") || strings.HasPrefix(raw, "//go:linknamestd ")
}

// HasTestingMainStart reports whether file f imports "testing" and references
// MainStart or Main (e.g. a helper in a normal .go file returning *testing.M).
func HasTestingMainStart(f *ast.File) bool {
	names := map[string]bool{}
	for _, spec := range f.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		if p != "testing" {
			continue
		}
		name := "testing"
		if spec.Name != nil {
			name = spec.Name.Name
		}
		names[name] = true
	}
	if len(names) == 0 {
		return false
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if found {
			return false
		}
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && names[id.Name] && (n.Sel.Name == "MainStart" || n.Sel.Name == "Main") {
				found = true
			}
		case *ast.Ident:
			if names["."] && (n.Name == "MainStart" || n.Name == "Main") {
				found = true
			}
		}
		return !found
	})
	return found
}

// ObservesTestFlags reports whether file f may observe -test.failfast /
// -test.run flags (imports "flag", references os.Args, or contains "failfast"
// in a string literal) and whether f calls testing.RunTests / testing.RunExamples
// (whose inner tests are affected by -test.run).
func ObservesTestFlags(f *ast.File) (readsFlags, runsInner bool) {
	osNames := map[string]bool{}
	testNames := map[string]bool{}
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := p
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch p {
		case "flag":
			readsFlags = true
		case "os":
			osNames[name] = true
		case "testing":
			testNames[name] = true
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if readsFlags && runsInner {
			return false
		}
		switch n := n.(type) {
		case *ast.BasicLit:
			if !readsFlags && n.Kind == token.STRING {
				if s, err := strconv.Unquote(n.Value); err == nil && strings.Contains(s, "failfast") {
					readsFlags = true
				}
			}
		case *ast.SelectorExpr:
			id, ok := n.X.(*ast.Ident)
			if !ok {
				break
			}
			if !readsFlags && osNames[id.Name] && n.Sel.Name == "Args" {
				readsFlags = true
			}
			if !runsInner && testNames[id.Name] && (n.Sel.Name == "RunTests" || n.Sel.Name == "RunExamples") {
				runsInner = true
			}
		case *ast.Ident:
			if !readsFlags && osNames["."] && n.Name == "Args" {
				readsFlags = true
			}
			if !runsInner && testNames["."] && (n.Name == "RunTests" || n.Name == "RunExamples") {
				runsInner = true
			}
		}
		return !readsFlags || !runsInner
	})
	return readsFlags, runsInner
}

// HasSharedPkgState reports whether file f may share state across tests
// (declares a non-blank package-level var or imports os/io/fs/syscall) and
// specifically whether it declares a non-blank package-level var.
func HasSharedPkgState(f *ast.File) (shared, pkgVar bool) {
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if p == "os" || p == "io/fs" || p == "syscall" {
			shared = true
		}
	}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, id := range vs.Names {
				if id.Name != "_" {
					return true, true
				}
			}
		}
	}
	return shared, false
}

// simpleTestMain reports whether TestMain(m *testing.M) has a body whose only
// reference to m (or any *testing.M) is a final direct os.Exit(m.Run()) call:
// nothing runs after m.Run() returns, and the process exit code is always
// m.Run()'s return code.
func simpleTestMain(fd *ast.FuncDecl, osExit func(*ast.SelectorExpr) bool, dotExit func(*ast.Ident) bool, tt testingTypes) bool {
	if fd.Body == nil || len(fd.Body.List) == 0 {
		return false
	}
	last, ok := fd.Body.List[len(fd.Body.List)-1].(*ast.ExprStmt)
	if !ok {
		return false
	}
	exitCall, ok := last.X.(*ast.CallExpr)
	if !ok || len(exitCall.Args) != 1 {
		return false
	}
	isExit := false
	switch fun := ast.Unparen(exitCall.Fun).(type) {
	case *ast.Ident:
		isExit = dotExit(fun)
	case *ast.SelectorExpr:
		isExit = osExit(fun)
	}
	if !isExit {
		return false
	}
	runCall, ok := ast.Unparen(exitCall.Args[0]).(*ast.CallExpr)
	if !ok {
		return false
	}
	runSel, ok := ast.Unparen(runCall.Fun).(*ast.SelectorExpr)
	if !ok || mRun(runSel, tt) == "" {
		return false
	}
	// Earlier statements must not touch any *testing.M (e.g. a second m.Run()).
	touched := false
	for _, stmt := range fd.Body.List[:len(fd.Body.List)-1] {
		ast.Inspect(stmt, func(n ast.Node) bool {
			if touched {
				return false
			}
			if id, ok := n.(*ast.Ident); ok && isM(id, tt) {
				touched = true
			}
			return !touched
		})
	}
	return !touched
}

// mRun returns what sel is if it is the Run method of a *testing.M: "value"
// for x.Run with x a *testing.M (isM), "method" for (*testing.M).Run, which
// takes one; "" for anything else, and for what the file does not show to
// be one (a struct field, an interface, a variable of another file).
func mRun(sel *ast.SelectorExpr, tt testingTypes) string {
	if sel.Sel.Name != "Run" {
		return ""
	}
	if p, ok := sel.X.(*ast.ParenExpr); ok && tt.ptr(p.X) == "M" {
		return "method"
	}
	if isM(sel.X, tt) {
		return "value"
	}
	return ""
}

// isT reports whether the file declares x as a *testing.T: a parameter or a
// variable of that type.
func isT(x *ast.Ident, tt testingTypes) bool {
	switch d := tt.decls[tt.off(x.Pos())].(type) {
	case *ast.Field:
		return tt.ptr(d.Type) == "T"
	case *ast.ValueSpec:
		return d.Type != nil && tt.ptr(d.Type) == "T"
	}
	return false
}

// isM reports whether the file shows x to be a *testing.M, without type
// information: a parameter of that type, a variable declared with it or
// with such a value (m2 := m, var m3 = m2), in parentheses. Results are
// memoized in tt.mMemo so long alias chains walk each declaration once.
func isM(x ast.Expr, tt testingTypes) bool {
	switch x := x.(type) {
	case *ast.ParenExpr:
		return isM(x.X, tt)
	case *ast.Ident:
		var names, values []ast.Expr
		switch d := tt.decls[tt.off(x.Pos())].(type) {
		case *ast.Field:
			return tt.ptr(d.Type) == "M"
		case *ast.ValueSpec:
			if d.Type != nil {
				return tt.ptr(d.Type) == "M"
			}
			for _, n := range d.Names {
				names = append(names, n)
			}
			values = d.Values
		case *ast.AssignStmt: // :=
			names, values = d.Lhs, d.Rhs
		}
		if len(names) != len(values) {
			return false
		}
		for i, n := range names {
			if id, ok := n.(*ast.Ident); ok && id.Name == x.Name {
				switch tt.mMemo[id] {
				case 1:
					return false // cycle
				case 2:
					return false
				case 3:
					return true
				}
				tt.mMemo[id] = 1
				res := isM(values[i], tt)
				if res {
					tt.mMemo[id] = 3
				} else {
					tt.mMemo[id] = 2
				}
				return res
			}
		}
	}
	return false
}

// hidesRun reports whether the file may call m.Run() where Ran does not see
// the call: it takes Run as a value (r := m.Run, (*testing.M).Run), makes a
// *testing.M of its own (testing.MainStart), or uses one (isM) other than
// to call its Run method, to compare it, to name it again in a function
// (m2 := m, var m3 *testing.M = m), or to give it to a function of the file
// at a *testing.M parameter (whose uses the file shows): an interface or a
// struct holding it, a copy (*m), another file's or package's function
// (goleak.VerifyTestMain(m)) can all call Run unseen.
func hidesRun(f *ast.File, tt testingTypes) bool {
	var stack []ast.Node
	// up returns the index in stack of the node above stack[i] that is no
	// parenthesis (-1 for none), and the expression under it that holds
	// stack[i].
	up := func(i int) (int, ast.Node) {
		child := stack[i]
		for i--; i >= 0; i-- {
			if _, ok := stack[i].(*ast.ParenExpr); !ok {
				return i, child
			}
			child = stack[i]
		}
		return -1, child
	}
	// calledAt reports whether stack[i] is called at once: the function of
	// the call above it.
	calledAt := func(i int) bool {
		j, child := up(i)
		if j < 0 {
			return false
		}
		call, ok := stack[j].(*ast.CallExpr)
		return ok && call.Fun == child
	}
	// seen reports whether the *testing.M named by the last of stack is
	// used as hidesRun allows. A name that declares one, or is assigned
	// one, is no use of it.
	seen := func() bool {
		id := stack[len(stack)-1].(*ast.Ident)
		j, child := up(len(stack) - 1)
		if j < 0 {
			return false
		}
		x, _ := child.(ast.Expr)
		switch p := stack[j].(type) {
		case *ast.Field:
			return slices.Contains(p.Names, id)
		case *ast.SelectorExpr: // m.Run()
			return p.Sel.Name == "Run" && calledAt(j)
		case *ast.BinaryExpr:
			return p.Op == token.EQL || p.Op == token.NEQ
		case *ast.ValueSpec:
			if slices.Contains(p.Names, id) {
				return true
			}
			i := slices.Index(p.Values, x)
			return i >= 0 && len(p.Names) == len(p.Values) && (p.Names[i].Name == "_" || p.Type == nil || tt.ptr(p.Type) == "M")
		case *ast.AssignStmt:
			if slices.Contains(p.Lhs, x) {
				return true
			}
			i := slices.Index(p.Rhs, x)
			if i < 0 || len(p.Lhs) != len(p.Rhs) {
				return false
			}
			lhs, ok := p.Lhs[i].(*ast.Ident)
			// A name := declares here, not one it assigns again.
			return ok && (lhs.Name == "_" || p.Tok == token.DEFINE && tt.decls[tt.off(lhs.Pos())] == p)
		case *ast.CallExpr:
			i := slices.Index(p.Args, x)
			if i < 0 {
				return false
			}
			var params *ast.FieldList
			switch fun := ast.Unparen(p.Fun).(type) {
			case *ast.SelectorExpr: // (*testing.M).Run(m)
				return mRun(fun, tt) == "method"
			case *ast.FuncLit:
				params = fun.Type.Params
			case *ast.Ident:
				fd, ok := tt.decls[tt.off(fun.Pos())].(*ast.FuncDecl)
				if !ok || fd.Recv != nil || fd.Body == nil {
					return false
				}
				params = fd.Type.Params
			default:
				return false
			}
			for _, field := range params.List {
				if n := max(len(field.Names), 1); i >= n {
					i -= n
					continue
				}
				return tt.ptr(field.Type) == "M"
			}
		}
		return false
	}
	hidden := false
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *ast.SelectorExpr:
			x, ok := n.X.(*ast.Ident)
			if ok && (n.Sel.Name == "MainStart" || n.Sel.Name == "Main") && tt.pkgs[x.Name] && tt.decls[tt.off(x.Pos())] == nil {
				hidden = true
			}
			if mRun(n, tt) == "method" && !calledAt(len(stack)-1) {
				hidden = true
			}
		case *ast.Ident:
			if tt.pkgs["."] && (n.Name == "MainStart" || n.Name == "Main") && tt.decls[tt.off(n.Pos())] == nil {
				hidden = true
			}
			if isM(n, tt) && !seen() {
				hidden = true
			}
		}
		return true
	})
	return hidden
}

// testingTypes are a file's spellings of the testing package's T, F, M and
// B, without type information: x.T with x the testing import's name, T
// where testing is imported with a dot, an alias the file declares of one
// (type T = testing.T), and the type of the package's TestMain parameter
// (*M, *x.M), which go test calls with a *testing.M: an alias another file
// declares. A name declared in a function (type T = Other) hides them, as the
// parser's resolution shows (decls).
type testingTypes struct {
	pkgs      map[string]bool          // the testing imports' names: "." for a dot import
	top       map[*ast.TypeSpec]string // the file's aliases -> T, F, M or B
	elsewhere map[string]string        // M or x.M of TestMain, declared in another file -> M
	decls     map[int]any              // declsOf
	off       func(token.Pos) int      // the offsets of f's positions
	mMemo     map[*ast.Ident]int8      // memoized isM results: 1 visiting, 2 false, 3 true
}

func testingTypesOf(f *ast.File, pkgs map[string]bool, decls map[int]any, off func(token.Pos) int) testingTypes {
	tt := testingTypes{pkgs: pkgs, top: map[*ast.TypeSpec]string{}, elsewhere: map[string]string{}, decls: decls, off: off, mMemo: map[*ast.Ident]int8{}}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, sp := range gd.Specs {
			if ts := sp.(*ast.TypeSpec); ts.Assign.IsValid() {
				if k := tt.name(ts.Type); k != "" {
					tt.top[ts] = k
				}
			}
		}
	}
	for _, d := range f.Decls {
		// The package's TestMain, as go test finds it (cmd/go/internal/load:
		// TestMain taking *M or *x.M, not *T or *x.T).
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Recv != nil || fd.Name.Name != "TestMain" || !oneStar(fd, "M") {
			continue
		}
		switch x := fd.Type.Params.List[0].Type.(*ast.StarExpr).X.(type) {
		case *ast.Ident:
			switch d := decls[off(x.Pos())].(type) {
			case nil:
				tt.elsewhere[x.Name] = "M"
			case *ast.TypeSpec:
				tt.top[d] = "M"
			}
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && !pkgs[id.Name] {
				tt.elsewhere[id.Name+"."+x.Sel.Name] = "M"
			}
		}
	}
	return tt
}

// name returns which of testing's T, F, M and B t is, or "".
func (tt testingTypes) name(t ast.Expr) string {
	k := ""
	switch x := t.(type) {
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			if tt.pkgs[id.Name] {
				k = x.Sel.Name
			} else {
				k = tt.elsewhere[id.Name+"."+x.Sel.Name]
			}
		}
	case *ast.Ident:
		switch d := tt.decls[tt.off(x.Pos())].(type) {
		case nil: // of another file, or of the dot import
			if k = tt.elsewhere[x.Name]; k == "" && tt.pkgs["."] {
				k = x.Name
			}
		case *ast.TypeSpec:
			k = tt.top[d] // "" for one declared in a function
		}
	}
	if k != "T" && k != "F" && k != "M" && k != "B" {
		return ""
	}
	return k
}

// ptr returns which of testing's T, F, M and B t points to, or "".
func (tt testingTypes) ptr(t ast.Expr) string {
	if star, ok := t.(*ast.StarExpr); ok {
		return tt.name(star.X)
	}
	return ""
}

// exampleHash adds to an example's token hash h what go test compares its
// output with (exampleOutput), and whether it runs at all.
func exampleHash(h string, fd *ast.FuncDecl, comments []*ast.CommentGroup) string {
	if fd.Body == nil {
		return h
	}
	output, unordered, ok := exampleOutput(fd.Body, comments)
	if !ok {
		return h
	}
	sum := sha256.Sum256([]byte(h + "\x00" + strconv.FormatBool(unordered) + "\x00" + output))
	return hex.EncodeToString(sum[:8])
}

// outputPrefix starts the comment that holds an example's output (go/doc).
var outputPrefix = regexp.MustCompile(`(?i)^[[:space:]]*(unordered )?output:`)

// exampleOutput is what go test checks that an example prints, by go/doc's
// rules: the text after "Output:" or "Unordered output:" in the last comment
// of its body (ok: there is one, and the example runs), and whether in any
// order. comments are the file's, in order.
func exampleOutput(body *ast.BlockStmt, comments []*ast.CommentGroup) (output string, unordered, ok bool) {
	var last *ast.CommentGroup
	for i := sort.Search(len(comments), func(i int) bool { return comments[i].Pos() >= body.Pos() }); i < len(comments) && comments[i].End() <= body.End(); i++ {
		last = comments[i]
	}
	if last == nil {
		return "", false, false
	}
	text := last.Text()
	loc := outputPrefix.FindStringSubmatchIndex(text)
	if loc == nil {
		return "", false, false
	}
	text = strings.TrimLeft(text[loc[1]:], " ")
	return strings.TrimPrefix(text, "\n"), loc[2] >= 0, true
}

// testKind returns what go test takes fd for (cmd/go/internal/load's
// isTestFunc and go/doc's Examples): it looks at the spelling only, *T or
// *x.T, whatever x is (testing imported with a dot, under another name, an
// alias T): in a package that builds, a test's parameter is a *testing.T.
// testPrefix reports whether name can be a test's, a benchmark's, a fuzz
// target's or an example's (testKind).
func testPrefix(name string) bool {
	for _, p := range []string{"Test", "Benchmark", "Fuzz", "Example"} {
		if isTestName(name, p) {
			return true
		}
	}
	return false
}

func testKind(fd *ast.FuncDecl) string {
	if fd.Recv != nil {
		return ""
	}
	name := fd.Name.Name
	switch { // TestMain takes a *testing.M, or is a test
	case isTestName(name, "Test") && oneStar(fd, "T"):
		return "test"
	case isTestName(name, "Fuzz") && oneStar(fd, "F"):
		return "fuzz"
	case isTestName(name, "Benchmark") && oneStar(fd, "B"):
		return "bench"
	case isTestName(name, "Example") && fd.Type.Params.NumFields() == 0 && fd.Type.Results.NumFields() == 0:
		return "example"
	}
	return ""
}

// oneStar reports whether fd takes one parameter of type *typ or *x.typ and
// returns nothing, as go test reads it (cmd/go/internal/load's isTestFunc).
func oneStar(fd *ast.FuncDecl, typ string) bool {
	if fd.Type.Params.NumFields() != 1 || fd.Type.Results.NumFields() != 0 {
		return false
	}
	star, ok := fd.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch x := star.X.(type) {
	case *ast.Ident:
		return x.Name == typ
	case *ast.SelectorExpr:
		return x.Sel.Name == typ
	}
	return false
}

func isTestName(name, prefix string) bool {
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	if len(name) == len(prefix) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(name[len(prefix):])
	return !unicode.IsLower(r)
}

// GeneratedTestMain is a test file that adds a TestMain to a package without
// one. It exits with Run's code, so that failing to write the records fails
// the run; m.Run() is wrapped in Ran, as in a TestMain of the test files.
// taken are the identifiers of the package's files, in any build.
func GeneratedTestMain(pkg, rtImport string, taken []string) []byte {
	// The imports by names of gomutator's (Prefix): the package may
	// declare os or testing in a file that imports neither, and a name
	// like gomutator's own.
	p := Prefix(taken)
	return []byte("package " + pkg + "\n\nimport (\n\t" + p + "os \"os\"\n\t" + p + "testing \"testing\"\n\n\t" + p + "rt \"" + rtImport + "\"\n)\n\nfunc TestMain(m *" + p + "testing.M) { " + p + "rt.Main(m, " + p + "rt.Driver()); " + p + "os.Exit(" + p + "rt.Exiting(" + p + "rt.Ran(m.Run()))) }\n")
}

// UnseenFile is a test file whose init calls the runtime's Unseen as the
// binary starts, for a package pkg whose files (taken: their identifiers)
// do not call it themselves.
func UnseenFile(pkg, rtImport string, taken []string) []byte {
	rt := Prefix(taken) + "rt"
	return []byte("package " + pkg + "\n\nimport " + rt + " \"" + rtImport + "\"\n\nfunc init() { " + rt + ".Unseen() }\n")
}

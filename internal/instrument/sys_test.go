package instrument

import (
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/gomutator/internal/rtsrc"
)

// generated are the files gomutator adds to a package whose code it did
// not type-check with them: the package's test files are compiled with the
// first two, and a package main's files that are not instrumented with the
// second.
func generated(t *testing.T) map[string][]byte {
	t.Helper()
	fset := token.NewFileSet()
	src := "package p\n\nfunc F(a, b int) int { return a + b }\n"
	f, err := parser.ParseFile(fset, "p/p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := newInfo()
	pkg, err := (&types.Config{}).Check("example.com/m/p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	_, decls, sys := Instrument(&Package{Fset: fset, Types: pkg, Info: info, Files: []*SourceFile{{Rel: "p/p.go", Src: []byte(src), AST: f}}},
		&Options{RTImport: rtImport, Module: "example.com/m", Sys: true})
	return map[string][]byte{
		"decls.go":     decls,
		"sys.go":       sys,
		"main_sys.go":  SysFile(rtImport, nil),
		"main_test.go": GeneratedTestMain("p", rtImport, nil),
	}
}

// TestGeneratedNamesNoUniverse: the files gomutator adds to a package use
// no name of the universe (len, bool, nil, true): a package can declare
// any of them, in a test file too, which gomutator does not type-check
// with the package, and the name is then the package's. The call that gave
// the runtime the system calls had a function literal with bool, nil and
// len: a package with a test file's `func len([]byte) int` ran it, or did
// not compile.
func TestGeneratedNamesNoUniverse(t *testing.T) {
	for name, src := range generated(t) {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, src)
		}
		info := newInfo()
		conf := types.Config{Importer: &testImporter{fset: fset, std: importer.Default()}}
		if _, err := conf.Check("example.com/m/p", fset, []*ast.File{f}, info); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, src)
		}
		for id, obj := range info.Uses {
			if obj.Parent() == types.Universe {
				t.Errorf("%s uses %s of the universe:\n%s", name, id.Name, src)
			}
		}
		// What it declares for the package is gomutator's by its name, or
		// the function go test calls; so are its imports' names, which no
		// declaration of the package may share (the generated TestMain
		// imported os and testing by their own).
		for _, imp := range f.Imports {
			if imp.Name == nil || !strings.HasPrefix(imp.Name.Name, "_gm") {
				t.Errorf("%s imports %s by a name that is not gomutator's:\n%s", name, imp.Path.Value, src)
			}
		}
		for id, obj := range info.Defs {
			if obj != nil && obj.Parent() == obj.Pkg().Scope() && !strings.HasPrefix(id.Name, "_gm") && id.Name != "TestMain" {
				t.Errorf("%s declares %s:\n%s", name, id.Name, src)
			}
		}
	}
}

// TestSysOnEverySystem: the call that gives the runtime the system calls
// type-checks, with the runtime, against package syscall of every system
// Go builds for, but Plan 9, whose builds its constraint leaves it out of
// (package syscall has other functions there).
func TestSysOnEverySystem(t *testing.T) {
	out, err := exec.Command("go", "tool", "dist", "list").Output()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	saved := build.Default
	defer func() { build.Default = saved }()
	for port := range strings.FieldsSeq(string(out)) {
		goos, goarch, _ := strings.Cut(port, "/")
		if seen[goos] {
			continue
		}
		seen[goos] = true
		for name, src := range map[string][]byte{"p": generated(t)["sys.go"], "main": SysFile(rtImport, nil)} {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, "sys.go", src, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			expr, err := constraint.Parse(strings.TrimSpace(f.Comments[0].List[0].Text))
			if err != nil {
				t.Fatalf("%v\n%s", err, src)
			}
			if built := expr.Eval(func(tag string) bool { return tag == goos }); built != (goos != "plan9") {
				t.Errorf("%s: package %s's file is built: %v", goos, name, built)
			}
			if goos == "plan9" {
				continue
			}
			build.Default = saved
			build.Default.GOOS, build.Default.GOARCH, build.Default.CgoEnabled, build.Default.ToolTags = goos, goarch, false, toolTags(t, goos, goarch)
			std := importer.ForCompiler(fset, "source", nil)
			rtFile, err := parser.ParseFile(fset, "rt.go", rtsrc.Source(), 0)
			if err != nil {
				t.Fatal(err)
			}
			rtPkg, err := (&types.Config{Importer: std}).Check(rtImport, fset, []*ast.File{rtFile}, nil)
			if err != nil {
				t.Fatalf("%s: the runtime: %v", port, err)
			}
			conf := types.Config{Importer: &testImporter{fset: fset, std: std, rt: rtPkg}}
			if _, err := conf.Check("example.com/m/"+name, fset, []*ast.File{f}, nil); err != nil {
				t.Errorf("%s: package %s: %v\n%s", port, name, err, src)
			}
		}
	}
	if len(seen) < 15 {
		t.Errorf("%d systems: %v", len(seen), seen)
	}
}

// toolTags are the build tags of the toolchain for a system, as the go
// command has them: the files of the standard library go by them.
func toolTags(t *testing.T, goos, goarch string) []string {
	t.Helper()
	cmd := exec.Command("go", "list", "-f", "{{range context.ToolTags}}{{.}} {{end}}", "unsafe")
	cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s/%s: %v", goos, goarch, err)
	}
	return strings.Fields(string(out))
}

// TestHiddenNames: the functions and variables whose code uses a name of
// the universe that the package's test files declare (Package.Hidden) have
// no mutant: what the instrumentation knows of the name holds for Go's,
// and the test binary has the test files'. The others are mutated, and
// every function is still followed.
func TestHiddenNames(t *testing.T) {
	const src = "package p\n\nvar Room = cap(make([]int, 2)) + 1\n\n" +
		"func Size(s string) int { return len(s) + 1 }\n\nfunc Shadowed(len int) int { return len + 1 }\n\nfunc Next(a int) int { return a + 1 }\n"
	mutated := func(hidden map[string]bool) string {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p/p.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		info := newInfo()
		pkg, err := (&types.Config{}).Check("example.com/m/p", fset, []*ast.File{f}, info)
		if err != nil {
			t.Fatal(err)
		}
		res, _, _ := Instrument(&Package{Fset: fset, Types: pkg, Info: info, Files: []*SourceFile{{Rel: "p/p.go", Src: []byte(src), AST: f}}, Hidden: hidden},
			&Options{RTImport: rtImport, Module: "example.com/m"})
		fns := map[string]bool{}
		for _, m := range res[0].Mutants {
			fns[m.Func] = true
		}
		var probes []string
		for _, s := range res[0].Scopes {
			if s.Probe >= 0 {
				probes = append(probes, s.Name)
			}
		}
		return strings.Join(slices.Sorted(maps.Keys(fns)), " ") + " | " + strings.Join(probes, " ")
	}
	const all = "Next Shadowed Size var:Room"
	if got := mutated(nil); !strings.HasPrefix(got, all+" | ") {
		t.Fatalf("no name hidden: %s", got)
	}
	_, probes, _ := strings.Cut(mutated(nil), " | ")
	if probes != "Size Shadowed Next" {
		t.Fatalf("the functions followed: %s", probes)
	}
	// Shadowed's len is its own parameter: the test files' is not used.
	if got, want := mutated(map[string]bool{"len": true, "cap": true}), "Next Shadowed | "+probes; got != want {
		t.Errorf("len and cap hidden: %s, want %s", got, want)
	}
	if got, want := mutated(map[string]bool{"len": true}), "Next Shadowed var:Room | "+probes; got != want {
		t.Errorf("len hidden: %s, want %s", got, want)
	}
}

// TestHiddenNameOfMutant: a mutant has no name of the universe that the
// package's test files declare (Package.Hidden) and its function lacks:
// max is the mutant of min, and is left out where the test files have a
// max of their own. The function is mutated otherwise.
func TestHiddenNameOfMutant(t *testing.T) {
	const src = "package p\n\nfunc Low(a, b int) int { return min(a, b) + 1 }\n"
	for _, hidden := range []map[string]bool{nil, {"max": true}} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "p/p.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		info := newInfo()
		pkg, err := (&types.Config{}).Check("example.com/m/p", fset, []*ast.File{f}, info)
		if err != nil {
			t.Fatal(err)
		}
		res, _, _ := Instrument(&Package{Fset: fset, Types: pkg, Info: info, Files: []*SourceFile{{Rel: "p/p.go", Src: []byte(src), AST: f}}, Hidden: hidden},
			&Options{RTImport: rtImport, Module: "example.com/m"})
		var swapped, others int
		for _, m := range res[0].Mutants {
			if strings.Contains(m.Replacement, "max") {
				swapped++
			} else {
				others++
			}
		}
		if want := len(hidden) ^ 1; swapped != want || others == 0 || strings.Contains(string(res[0].Out), "max") != (want == 1) {
			t.Errorf("hidden %v: %d mutants with max, want %d; %d others\n%s", hidden, swapped, want, others, res[0].Out)
		}
	}
}

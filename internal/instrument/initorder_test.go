package instrument

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"testing/quick"
)

// initOrderGen writes the files of a random package whose variables are
// initialized by code: constants, other variables, and calls of functions
// that use variables and call functions, declared in any file and before or
// after their uses.
type initOrderGen struct {
	r     *rand.Rand
	files []strings.Builder
}

// A variable, or a function, uses only those made before it: no cycle.
func (g *initOrderGen) gen() []string {
	g.files = make([]strings.Builder, 1+g.r.IntN(4))
	for i := range g.files {
		g.files[i].WriteString("package p\n\n")
		if g.r.IntN(2) == 0 {
			// The files' variables go after the first file's imports.
			g.files[i].WriteString([]string{"import \"errors\"\n\nvar _ = errors.New\n\n", "import (\n\t\"strings\"\n)\n\nvar _ = strings.ToUpper\n\n"}[g.r.IntN(2)])
		}
	}
	var vars, funcs []string
	operand := func() string {
		switch k := g.r.IntN(6); {
		case k < 2 && len(vars) > 0:
			return vars[g.r.IntN(len(vars))]
		case k < 5 && len(funcs) > 0:
			return funcs[g.r.IntN(len(funcs))] + "()"
		}
		return fmt.Sprint(g.r.IntN(9))
	}
	expr := func() string {
		e := operand()
		for range g.r.IntN(3) {
			e += []string{" + ", " - ", " * "}[g.r.IntN(3)] + operand()
		}
		return e
	}
	for range 2 + g.r.IntN(12) {
		f := &g.files[g.r.IntN(len(g.files))]
		switch g.r.IntN(8) {
		case 0, 1, 2:
			name := fmt.Sprintf("f%d", len(funcs))
			fmt.Fprintf(f, "func %s() int {\n\tif %s > 3 {\n\t\treturn %s\n\t}\n\treturn %s\n}\n\n", name, expr(), expr(), expr())
			funcs = append(funcs, name)
		case 3:
			fmt.Fprintf(f, "func init() { _ = %s }\n\n", expr())
		case 4:
			fmt.Fprintf(f, "var _ = %s\n\n", expr())
		case 5:
			a, b := fmt.Sprintf("v%d", len(vars)), fmt.Sprintf("v%d", len(vars)+1)
			fmt.Fprintf(f, "var %s, %s = %s, %s\n\n", a, b, expr(), expr())
			vars = append(vars, a, b)
		default:
			name := fmt.Sprintf("v%d", len(vars))
			fmt.Fprintf(f, "var %s = %s\n\n", name, expr())
			vars = append(vars, name)
		}
	}
	srcs := make([]string, len(g.files))
	for i := range g.files {
		srcs[i] = g.files[i].String()
	}
	return srcs
}

// fileVar matches the variable of an instrumented file.
var fileVar = regexp.MustCompile(`\b_gm\w*F_[0-9a-f]{8}\b`)

// initOrder type-checks the files of a package and returns the order in
// which Go initializes its variables (the compiler's is the type checker's),
// as the initializers' texts, with the package and its files.
func initOrder(t *testing.T, fset *token.FileSet, im types.Importer, names []string, srcs [][]byte) ([]string, *types.Package, *types.Info, []*ast.File) {
	t.Helper()
	var files []*ast.File
	for i, src := range srcs {
		f, err := parser.ParseFile(fset, names[i], src, parser.ParseComments)
		if err != nil {
			t.Fatalf("%v\n%s", err, src)
		}
		files = append(files, f)
	}
	info := newInfo()
	pkg, err := (&types.Config{Importer: im}).Check("example.com/m/p", fset, files, info)
	if err != nil {
		t.Fatalf("%v\n%s", err, srcs)
	}
	var order []string
	for _, in := range info.InitOrder {
		var lhs []string
		for _, v := range in.Lhs {
			lhs = append(lhs, v.Name())
		}
		order = append(order, strings.Join(lhs, ","))
	}
	return order, pkg, info, files
}

// TestInitOrderKept: the instrumented package initializes its variables in
// the order the source does (spec/GomutatorSpec/InitOrder.lean,
// var_order_kept): Go takes, again and again, the first variable declared
// that waits for none, and a variable waits for those the functions it
// calls use. The files' variables wait for nothing and are declared before
// every variable of the package, in a file of their own that is its first;
// so is the call that gives the runtime the system calls (Sys), in the file
// that follows it.
//
// A file's variable declared at the end of its file, as it was, let a
// variable declared after one that called a function of the file go first.
func TestInitOrderKept(t *testing.T) {
	mutants := 0
	check := func(t *testing.T, srcs []string, sys bool) bool {
		t.Helper()
		names := make([]string, len(srcs))
		in := make([][]byte, len(srcs))
		for i, s := range srcs {
			names[i], in[i] = fmt.Sprintf("p/%c.go", 'a'+i), []byte(s)
		}
		fset := token.NewFileSet()
		want, pkg, info, files := initOrder(t, fset, importer.Default(), names, in)
		var sf []*SourceFile
		for i := range srcs {
			sf = append(sf, &SourceFile{Rel: names[i], Src: in[i], AST: files[i]})
		}
		res, decls, sysCall := Instrument(&Package{Fset: fset, Types: pkg, Info: info, Files: sf}, &Options{RTImport: rtImport, Module: "example.com/m", Sys: sys})
		// As the go command gives them to the compiler, sorted by name:
		// the file of the variables first, then the one of Sys's call.
		outNames, out := []string{"p/" + declsName}, [][]byte{decls}
		if (sysCall != nil) != sys {
			t.Errorf("Sys %v: the file of its call is\n%s", sys, sysCall)
		}
		if sys {
			outNames, out = append(outNames, "p/"+sysName), append(out, sysCall)
		}
		for i, r := range res {
			outNames, out = append(outNames, names[i]), append(out, r.Out)
			mutants += len(r.Mutants)
			// A build that leaves out other files of the package (one for
			// another system) has this one with the file of the variables:
			// its variable is declared there, not in a file of the source.
			for _, v := range fileVar.FindAllString(string(r.Out), -1) {
				if !strings.Contains(string(decls), "\nvar "+v+" = ") {
					t.Errorf("%s uses %s, which the file of the variables does not declare:\n%s", names[i], v, decls)
				}
			}
		}
		fset2 := token.NewFileSet()
		got, _, _, _ := initOrder(t, fset2, &testImporter{fset: fset2, std: importer.Default()}, outNames, out)
		// The variables added come first, and wait for nothing: the files',
		// then Sys's. The source's follow as they were.
		added := len(srcs)
		if sys {
			added++
		}
		ok := len(got) == added+len(want)
		for i := 0; ok && i < len(got); i++ {
			if i < added {
				ok = got[i] == "_" && sys && i == len(srcs) || strings.HasPrefix(got[i], "_gmF_")
			} else {
				ok = got[i] == want[i-added]
			}
		}
		if !ok {
			t.Errorf("initialization order %v, want %d added and %v\n%s", got, added, want, strings.Join(srcs, "\n// ----\n"))
		}
		return ok
	}

	for name, srcs := range map[string][]string{
		// As it was found: A waits for the variables of both files, B for
		// its file's only.
		"a function of a later file": {
			"package p\n\nvar Seen string\n\nfunc mark(s string) string { Seen += s; return s }\n\nvar A = mark(first())\n\nvar B = mark(\"B\")\n",
			"package p\n\nfunc first() string { return \"A\" }\n",
		},
		"a variable of a later file": {
			"package p\n\nimport \"errors\"\n\nvar A = f()\n\nvar B = len(errors.New(\"b\").Error()) + 1\n",
			"package p\n\nvar C = B - 1\n\nfunc f() int { return C + 1 }\n",
		},
		"a mutated initializer": {"package p // P\n\nvar A, B = 5, 2 + 3\n\nvar C = 1 - 2\n\nvar D = 2\n"},
	} {
		for _, sys := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/Sys=%v", name, sys), func(t *testing.T) { check(t, srcs, sys) })
		}
	}
	f := func(seed uint64) bool {
		g := &initOrderGen{r: rand.New(rand.NewPCG(seed, 0))}
		return check(t, g.gen(), seed%2 == 0)
	}
	if err := quick.Check(f, quickConfig(t, quick.Config{MaxCount: 300})); err != nil {
		t.Error(err)
	}
	if mutants < 1000 {
		t.Errorf("%d mutants in all: are the packages instrumented?", mutants)
	}
}

// TestInitOrderKeptMain covers Review 27 #1: package main files emit no
// package-level variables at all (only helper functions calling rt.FileFor),
// so both single-file and multi-file package main builds preserve the exact
// variable initialization order of uninstrumented Go.
func TestInitOrderKeptMain(t *testing.T) {
	check := func(t *testing.T, srcs []string, sys bool) bool {
		t.Helper()
		names := make([]string, len(srcs))
		in := make([][]byte, len(srcs))
		for i, s := range srcs {
			names[i], in[i] = fmt.Sprintf("cmd/tool/%c.go", 'a'+i), []byte(s)
		}
		fset := token.NewFileSet()
		want, pkg, info, files := initOrder(t, fset, importer.Default(), names, in)
		var sf []*SourceFile
		for i := range srcs {
			sf = append(sf, &SourceFile{Rel: names[i], Src: in[i], AST: files[i]})
		}
		res, decls, sysCall := Instrument(&Package{Fset: fset, Types: pkg, Info: info, Files: sf}, &Options{RTImport: rtImport, Module: "example.com/m", Sys: sys})
		if decls != nil {
			t.Errorf("package main unexpectedly emitted decls file:\n%s", decls)
		}
		var outNames []string
		var out [][]byte
		if sys {
			outNames, out = append(outNames, "cmd/tool/"+sysName), append(out, sysCall)
		}
		for i, r := range res {
			outNames, out = append(outNames, names[i]), append(out, r.Out)
		}
		fset2 := token.NewFileSet()
		got, _, _, _ := initOrder(t, fset2, &testImporter{fset: fset2, std: importer.Default()}, outNames, out)
		added := 0
		if sys {
			added = 1
		}
		ok := len(got) == added+len(want) && (!sys || got[0] == "_")
		for i := added; ok && i < len(got); i++ {
			ok = got[i] == want[i-added]
		}
		if !ok {
			t.Errorf("package main init order %v, want %d added and %v\n%s", got, added, want, strings.Join(srcs, "\n// ----\n"))
		}
		return ok
	}
	for name, srcs := range map[string][]string{
		"single_file_local_helper": {
			"package main\n\nvar Seen string\n\nfunc mark(s string) string { Seen += s; return s }\n\nfunc local() string { return mark(\"A\") }\n\nvar A = local()\n\nvar B = mark(\"B\")\n\nfunc main() {}\n",
		},
		"two_files_later_helper": {
			"package main\n\nvar Seen string\n\nfunc mark(s string) string { Seen += s; return s }\n\nvar A = mark(first())\n\nvar B = mark(\"B\")\n\nfunc main() {}\n",
			"package main\n\nfunc first() string { return \"A\" }\n",
		},
	} {
		for _, sys := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/Sys=%v", name, sys), func(t *testing.T) { check(t, srcs, sys) })
		}
	}
	f := func(seed uint64) bool {
		g := &initOrderGen{r: rand.New(rand.NewPCG(seed, 0))}
		srcs := g.gen()
		for i, s := range srcs {
			srcs[i] = strings.Replace(s, "package p", "package main", 1)
		}
		return check(t, srcs, seed%2 == 0)
	}
	if err := quick.Check(f, quickConfig(t, quick.Config{MaxCount: 100})); err != nil {
		t.Error(err)
	}
}

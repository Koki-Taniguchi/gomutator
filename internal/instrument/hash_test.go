package instrument

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestDeclHashFunctions: a function counts in its file's declarations hash
// by what code that does not enter it can tell, its name, receiver and
// signature (a method set, the type of a function value, one more init),
// and not by its body, which counts where it is entered.
func TestDeclHashFunctions(t *testing.T) {
	const src = `package p

type T struct{}

func (T) Ready() {}

func Probe() bool { return true }

func init() {}
`
	base := instrumentSrc(t, src, nil).DeclHash
	for _, c := range []struct {
		old, new string
		same     bool
	}{
		{"func (T) Ready() {}", "func (*T) Ready() {}", false},
		{"func (T) Ready() {}", "func (T) Steady() {}", false},
		{"func (T) Ready() {}", "func (T) Ready(int) {}", false},
		{"func (T) Ready() {}", "", false},
		{"func (T) Ready() {}", "func (T) Ready() {}\n\nfunc (T) Steady() {}", false},
		{"func Probe() bool { return true }", "func Probe() int { return 1 }", false},
		{"func init() {}", "func init() {}\n\nfunc init() {}", false},
		{"func (T) Ready() {}", "func (T) Ready() { _ = 1 }", true},
		{"func Probe() bool { return true }", "func Probe() bool { return false }", true},
		{"func init() {}", "func init() { _ = 1 }", true},
		{"func (T) Ready() {}", "// Ready.\nfunc (T) Ready() {\n}", true},
	} {
		got := instrumentSrc(t, strings.Replace(src, c.old, c.new, 1), nil).DeclHash
		if (got == base) != c.same {
			t.Errorf("%q -> %q: same hash %v, want %v", c.old, c.new, got == base, c.same)
		}
	}
}

// initOrderHash type-checks files (by name) as one package and returns its
// InitOrderHash.
func initOrderHash(t *testing.T, files map[string]string) string {
	t.Helper()
	fset := token.NewFileSet()
	var asts []*ast.File
	var srcs []*SourceFile
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := parser.ParseFile(fset, "p/"+name, files[name], parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		asts = append(asts, f)
		srcs = append(srcs, &SourceFile{Rel: "p/" + name, Src: []byte(files[name]), AST: f})
	}
	info := newInfo()
	pkg, err := (&types.Config{Importer: importer.Default()}).Check("example.com/m/p", fset, asts, info)
	if err != nil {
		t.Fatal(err)
	}
	return InitOrderHash(&Package{Fset: fset, Types: pkg, Info: info, Files: srcs})
}

// TestInitOrderHash: the hash changes exactly when the order in which the
// package's variables are initialized does, which an edit of a function no
// initializer calls can change (the order follows what the initializers
// refer to, through the bodies of the functions and methods they name), in
// another file too; not with an edit that keeps the order, nor with where
// the initializers are in their files.
func TestInitOrderHash(t *testing.T) {
	const a = `package p

type T struct{}

func (T) method() int { return 0 }

var Seen string

func add(s string) int { Seen += s; return 0 }

var A = func() int { _, _ = latent, T.method; return add("A") }()

var B = add(tag())
`
	const z = `package p

func latent() int { return deeper() }

func deeper() int { return 0 }

func tag() string { return "B" }

func unused() int { return 7 }
`
	base := initOrderHash(t, map[string]string{"a.go": a, "z.go": z})
	if len(base) != 16 {
		t.Errorf("hash %q", base)
	}
	for _, c := range []struct {
		file, old, new string
		same           bool
	}{
		{"z.go", "func deeper() int { return 0 }", "func deeper() int { return B }", false},          // A after B, through latent
		{"a.go", "func (T) method() int { return 0 }", "func (T) method() int { return B }", false},  // through a method expression
		{"a.go", `var B = add(tag())`, "var B = add(tag())\n\nvar C = add(\"C\")", false},            // one more initializer
		{"z.go", "func deeper() int { return 0 }", "func deeper() int { return 1 }", true},           // named by A's, the order kept
		{"z.go", "func unused() int { return 7 }", "func unused() int { return B }", true},           // no initializer names it
		{"z.go", `func tag() string { return "B" }`, `func tag() string { return "C" }`, true},       // called by B's, the order kept
		{"a.go", "var Seen string", "// Seen is the order.\nvar Seen string\n\nfunc pad() {}", true}, // the initializers further down
	} {
		files := map[string]string{"a.go": a, "z.go": z}
		if !strings.Contains(files[c.file], c.old) {
			t.Fatalf("%s does not contain %q", c.file, c.old)
		}
		files[c.file] = strings.Replace(files[c.file], c.old, c.new, 1)
		if got := initOrderHash(t, files); (got == base) != c.same {
			t.Errorf("%s: %q -> %q: same hash %v, want %v", c.file, c.old, c.new, got == base, c.same)
		}
	}
}

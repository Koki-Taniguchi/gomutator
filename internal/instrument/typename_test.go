package instrument

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"testing"
)

// srcImporter type-checks the packages in src from source and imports the
// others from the standard library.
type srcImporter struct {
	fset *token.FileSet
	std  types.Importer
	src  map[string]string
	pkgs map[string]*types.Package
}

func (im *srcImporter) Import(path string) (*types.Package, error) {
	if p, ok := im.pkgs[path]; ok {
		return p, nil
	}
	src, ok := im.src[path]
	if !ok {
		return im.std.Import(path)
	}
	f, err := parser.ParseFile(im.fset, path+".go", src, 0)
	if err != nil {
		return nil, err
	}
	p, err := (&types.Config{Importer: im}).Check(path, im.fset, []*ast.File{f}, nil)
	im.pkgs[path] = p
	return p, err
}

// TestTypeExpr: a type is written as it resolves at the position, or not at
// all when it cannot be named there.
func TestTypeExpr(t *testing.T) {
	fset := token.NewFileSet()
	im := &srcImporter{fset: fset, std: importer.Default(), pkgs: map[string]*types.Package{}, src: map[string]string{
		"example.com/m/q": `package q

import "bytes"

type T struct{ N int }
type t struct{}
type S struct{ n int }
type G[X any] struct{ X X }
type A = T
type I interface{ M() }
type hidden interface{ M() }

func NewT() *t                { return nil }
func Buf() *bytes.Buffer      { return nil }

type b = T
type GA[X any] = G[X]

var (
	Anon struct{ n int }
	Pub  struct{ N int }
	M    map[t]int
	ME   map[string]t
	Fn   func(t)
	E    interface{ hidden }
	U    interface{ m() }
	IE   interface{ M() }
	IM   interface{ M(t) }
	IEmb interface{ I }
	PT   struct{ T t }
	VB   b
)
`,
		"example.com/m/internal/z":     "package z\n\ntype Z int\n",
		"example.com/other/internal/y": "package y\n\ntype Y int\n",
	}}
	src := `package p

import (
	qq "example.com/m/q"
	"example.com/m/internal/z"
	"example.com/other/internal/y"
	"strings"
)

type local int

var outside = 0

func F[X any](x X) {
	type inner int
	var (
		vT     qq.T
		vt     = qq.NewT()
		vS     qq.S
		vAnon  = qq.Anon
		vPub   = qq.Pub
		vGen   qq.G[local]
		vInner qq.G[inner]
		vX     X
		vMap   map[string][]*z.Z
		vY     y.Y
		vChan  chan<- qq.T
		vFunc  func(int) (string, error)
		vI     qq.I
		vIface interface{ M() }
		vAlias [3]qq.A
		vB     *strings.Builder
		vBuf   = qq.Buf()
		vM     = qq.M
		vFn    = qq.Fn
		vE     = qq.E
		vU     = qq.U
		vME    = qq.ME
		vIE    = qq.IE
		vIM    = qq.IM
		vIEmb  = qq.IEmb
		vPT    = qq.PT
		vVB    = qq.VB
		vGA    qq.GA[local]
		vGAin  qq.GA[inner]
		vOwn   struct{ n int }
		vOwnI  interface{ m() }
	)
	_, _, _, _, _, _, _, _, _, _, _ = vT, vt, vS, vAnon, vPub, vGen, vInner, vX, vMap, vY, vChan
	_, _, _, _, _, _, _, _, _, _ = vFunc, vI, vIface, vAlias, vB, vBuf, vM, vFn, vE, vU
	_, _, _, _, _, _, _, _, _, _ = vME, vIE, vIM, vIEmb, vPT, vVB, vGA, vGAin, vOwn, vOwnI
	here := 0
	_ = here
	{
		strings := 0
		local := 0
		shadowed := strings + local
		_ = shadowed
	}
}
`
	f, err := parser.ParseFile(fset, "p/p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	info := newInfo()
	pkg, err := (&types.Config{Importer: im}).Check("example.com/m/p", fset, []*ast.File{f}, info)
	if err != nil {
		t.Fatal(err)
	}
	def := func(name string) types.Object {
		for id, obj := range info.Defs {
			if id.Name == name && obj != nil {
				return obj
			}
		}
		t.Fatalf("no %s", name)
		return nil
	}
	c := newCollector(&Package{Fset: fset, Types: pkg, Info: info, Files: nil}, &SourceFile{Rel: "p/p.go", Src: []byte(src), AST: f}, &Options{RTImport: rtImport})
	var needs []string
	for _, tc := range []struct {
		v, at string // the variable whose type is written, and where
		want  string // "": cannot be written
	}{
		{"vT", "here", "qq.T"},
		{"vt", "here", ""},     // unexported, of another package
		{"vS", "here", "qq.S"}, // a named type hides its fields
		{"vAnon", "here", ""},  // an unexported field of another package
		{"vPub", "here", "struct{N int}"},
		{"vGen", "here", "qq.G[local]"},
		{"vInner", "here", "qq.G[inner]"},
		{"vInner", "outside", ""}, // inner is F's
		{"vX", "here", "X"},
		{"vX", "outside", ""}, // F's type parameter
		{"vMap", "here", "map[string][]*z.Z"},
		{"vY", "here", ""}, // another module's internal package
		{"vChan", "here", "chan<- qq.T"},
		{"vFunc", "here", "func(int) (string, error)"},
		{"vI", "here", "qq.I"},
		{"vIface", "here", "interface{M()}"},
		{"vAlias", "here", "[3]qq.A"},
		{"vB", "here", "*strings.Builder"},
		{"vB", "shadowed", "*_gmq0.Builder"}, // a local strings hides the import
		{"vBuf", "here", "*_gmq1.Buffer"},    // bytes is not imported
		{"vM", "here", ""},                   // an unexported key type
		{"vFn", "here", ""},                  // an unexported parameter type
		{"vE", "here", ""},                   // an unexported embedded interface
		{"vU", "here", ""},                   // an unexported method
		{"vBuf", "here", "*_gmq1.Buffer"},    // the same alias again
		{"vME", "here", ""},                  // an unexported element type
		{"vIE", "here", "interface{M()}"},
		{"vIM", "here", ""}, // a method's unexported parameter type
		{"vIEmb", "here", "interface{qq.I}"},
		{"vPT", "here", ""}, // an exported field of an unexported type
		{"vVB", "here", ""}, // an unexported alias
		{"vGA", "here", "qq.GA[local]"},
		{"vGAin", "outside", ""}, // an alias's type argument
		{"vOwn", "here", "struct{n int}"},
		{"vOwnI", "here", "interface{m()}"},
	} {
		got, n, ok := c.typeExpr(def(tc.v).Type(), def(tc.at).Pos())
		if ok != (tc.want != "") || got != tc.want {
			t.Errorf("%s at %s: %q, %v, want %q", tc.v, tc.at, got, ok, tc.want)
		}
		needs = append(needs, n...)
	}
	if strings.Join(needs, ",") != "strings,bytes,bytes" {
		t.Errorf("imports needed: %v, want strings, bytes, bytes", needs)
	}

	local, _ := pkg.Scope().Lookup("local").(*types.TypeName)
	for _, tc := range []struct {
		t    types.Type
		at   string
		want string
	}{
		{types.Typ[types.UntypedInt], "here", "int"},
		{types.Typ[types.UntypedFloat], "here", "float64"},
		{types.Typ[types.UntypedNil], "here", ""},
		{types.NewTuple(), "here", ""},
		{local.Type(), "here", "local"},
		{local.Type(), "shadowed", ""}, // a local variable hides the type
		// Exported, but not declared at the package level of its package.
		{types.NewNamed(types.NewTypeName(token.NoPos, im.pkgs["example.com/m/q"], "Local", nil), types.Typ[types.Int], nil), "here", ""},
	} {
		got, _, ok := c.typeExpr(tc.t, def(tc.at).Pos())
		if ok != (tc.want != "") || got != tc.want {
			t.Errorf("%s at %s: %q, %v, want %q", tc.t, tc.at, got, ok, tc.want)
		}
	}
}

// TestImportable: the internal rule of the go command.
func TestImportable(t *testing.T) {
	for _, c := range []struct {
		path, from string
		want       bool
	}{
		{"example.com/m/q", "example.com/m/p", true},
		{"example.com/m/internal/z", "example.com/m/p", true},
		{"example.com/m/internal/z", "example.com/m", true},
		{"example.com/m/p/internal/z", "example.com/m/q", false},
		{"example.com/m/p/internal", "example.com/m/p/x", true},
		{"example.com/m/p/internal", "example.com/m/q", false},
		{"example.com/other/internal/y", "example.com/m/p", false},
		{"example.com/mm/internal/y", "example.com/m/p", false},
		{"internal/abi", "example.com/m/p", false},
		{"internal/abi", "runtime", true},
		{"internal", "runtime", true},
		{"internal", "example.com/m/p", false},
		{"example.com/m/internal/z", "example.com/mm/p", false},
		{"main", "example.com/m/p", false},
	} {
		if got := importable(c.path, c.from); got != c.want {
			t.Errorf("importable(%q, %q) = %v, want %v", c.path, c.from, got, c.want)
		}
	}
}

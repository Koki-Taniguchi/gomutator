package engine

import (
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
)

// knownOS and knownArch are the systems and the architectures the go
// command reads at the end of a file's name, to build the file for them
// only (internal/syslist's KnownOS and KnownArch; TestKnownSystems holds
// them against the toolchain's source).
var knownOS = set("aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js", "linux", "nacl", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos")

var knownArch = set("386", "amd64", "amd64p32", "arm", "armbe", "arm64", "arm64be", "loong64", "mips", "mipsle", "mips64", "mips64le", "mips64p32", "mips64p32le",
	"ppc", "ppc64", "ppc64le", "riscv", "riscv64", "s390", "s390x", "sparc", "sparc64", "wasm")

func set(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

// fileConstraint returns the build constraint of the Go file f, named name:
// its //go:build line, or its // +build lines without one, and the system
// and architecture its name ends with (go/build's goodOSArchFile, which
// reads them as tags); nil for a file every build has.
func fileConstraint(name string, f *ast.File) constraint.Expr {
	var x, plus constraint.Expr
	and := func(a, b constraint.Expr) constraint.Expr {
		if a == nil {
			return b
		}
		return &constraint.AndExpr{X: a, Y: b}
	}
	for _, g := range f.Comments {
		if g.Pos() > f.Package {
			break
		}
		for _, c := range g.List {
			e, err := constraint.Parse(c.Text)
			if err != nil {
				continue
			}
			if constraint.IsGoBuild(c.Text) {
				x = e
			} else {
				plus = and(plus, e)
			}
		}
	}
	if x == nil {
		x = plus
	}
	name, _, _ = strings.Cut(name, ".")
	if i := strings.Index(name, "_"); i >= 0 {
		l := strings.Split(name[i:], "_")
		if n := len(l); l[n-1] == "test" {
			l = l[:n-1]
		}
		if n := len(l); n >= 2 && knownOS[l[n-2]] && knownArch[l[n-1]] {
			x = and(and(x, &constraint.TagExpr{Tag: l[n-2]}), &constraint.TagExpr{Tag: l[n-1]})
		} else if n >= 1 && (knownOS[l[n-1]] || knownArch[l[n-1]]) {
			x = and(x, &constraint.TagExpr{Tag: l[n-1]})
		}
	}
	return x
}

// otherTestMains returns the build constraint of a TestMain gomutator adds
// to the tests of package p, which has none in this build: not the builds
// of the files of its directory that this one leaves out and that name
// TestMain (namesTestMain). A test binary has one TestMain, and a go test
// the tests start with other tags, or for another system, builds the
// directory with the overlay's files: the TestMain of a file it has then
// is the one. nil where no such file is.
func otherTestMains(p *listPkg) constraint.Expr {
	var x constraint.Expr
	fset := token.NewFileSet()
	for _, n := range p.IgnoredGoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(p.Dir, n), nil, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil || !namesTestMain(f) {
			continue // a file that does not parse is in no build that goes on
		}
		c := fileConstraint(n, f)
		if c == nil {
			continue
		}
		var not constraint.Expr = &constraint.NotExpr{X: c}
		if x != nil {
			not = &constraint.AndExpr{X: x, Y: not}
		}
		x = not
	}
	return x
}

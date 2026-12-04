package instrument

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

// Differs returns the declarations of files that mean another thing where
// the package is built with its test files: the function declarations, the
// specifications of variables and the specifications of types in which an
// expression, an identifier or a selector has not the same type, value,
// object or selection in the two type-checkings of the same syntax, alone
// (a) and with the test files (b), in the order of the files.
//
// A test file adds to the package's block: a name there takes the place of
// the universe's in every file (len), and a method takes the place of one
// an embedded field gave the type, or of a field of one (T{}.V() is the
// method of the embedded Inner until a test file declares (T).V, with
// another result perhaps). The instrumentation is made from a, and compiled
// in the package's test binary as b has it: a declaration that differs is
// not its to rewrite.
//
// Constants are not looked at themselves (no code of theirs is mutated): a
// declaration that uses one whose value or type changed differs by it.
func Differs(files []*ast.File, a, b *types.Info) []ast.Node {
	return DiffersIn(nil, files, a, b)
}

// DiffersIn is like Differs, and uses fset (when non-nil) to compare object
// declaration positions by file, line and column when objects come from
// separate export-data loads (e.g. a package type-checked against plain p vs
// p [p.test]).
func DiffersIn(fset *token.FileSet, files []*ast.File, a, b *types.Info) []ast.Node {
	ctx := &diffCtx{fset: fset, types: map[types.Type]string{}}
	var out []ast.Node
	for _, f := range files {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if ctx.differs(d, a, b) {
					out = append(out, d)
				}
			case *ast.GenDecl:
				if d.Tok != token.VAR && d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					if ctx.differs(spec, a, b) {
						out = append(out, spec)
					}
				}
			}
		}
	}
	return out
}

type diffCtx struct {
	fset  *token.FileSet
	types map[types.Type]string
}

func (c *diffCtx) differs(root ast.Node, a, b *types.Info) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		if found || n == nil {
			return false
		}
		if e, ok := n.(ast.Expr); ok {
			ta, oka := a.Types[e]
			tb, okb := b.Types[e]
			found = oka != okb || oka && !c.sameTypeAndValue(ta, tb)
		}
		switch n := n.(type) {
		case *ast.Ident:
			found = found || !c.sameObject(a.Uses[n], b.Uses[n]) || !c.sameObject(a.Defs[n], b.Defs[n])
		case *ast.SelectorExpr:
			found = found || !c.sameSelection(a.Selections[n], b.Selections[n])
		}
		found = found || !c.sameObject(a.Implicits[n], b.Implicits[n])
		return !found
	})
	return found
}

// typeString writes a type with the paths of its packages, memoized for the
// duration of one Differs call so large anonymous types are formatted at most
// once per types.Type (Codex review 25, 11).
func (c *diffCtx) typeString(t types.Type) string {
	if t == nil {
		return ""
	}
	if s, ok := c.types[t]; ok {
		return s
	}
	s := types.TypeString(t, func(p *types.Package) string { return p.Path() })
	c.types[t] = s
	return s
}

func (c *diffCtx) samePos(a, b token.Pos) bool {
	if a == b {
		return true
	}
	if c.fset == nil || !a.IsValid() || !b.IsValid() {
		return false
	}
	pa := c.fset.PositionFor(a, false)
	pb := c.fset.PositionFor(b, false)
	return pa.Filename == pb.Filename && pa.Line == pb.Line && pa.Column == pb.Column
}

func (c *diffCtx) sameTypeAndValue(a, b types.TypeAndValue) bool {
	if a.IsVoid() != b.IsVoid() || a.IsType() != b.IsType() || a.IsBuiltin() != b.IsBuiltin() || a.IsValue() != b.IsValue() ||
		a.IsNil() != b.IsNil() || a.Addressable() != b.Addressable() || a.Assignable() != b.Assignable() || a.HasOk() != b.HasOk() {
		return false
	}
	if (a.Value == nil) != (b.Value == nil) || a.Value != nil && (a.Value.Kind() != b.Value.Kind() || a.Value.ExactString() != b.Value.ExactString()) {
		return false
	}
	return c.typeString(a.Type) == c.typeString(b.Type)
}

// sameObject reports whether the two type-checkings mean the same by a
// name: the object declared at the same place (they share the syntax, and
// what they import), of the same kind and type; or none in both.
func (c *diffCtx) sameObject(a, b types.Object) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	pa, pb := "", ""
	if a.Pkg() != nil {
		pa = a.Pkg().Path()
	}
	if b.Pkg() != nil {
		pb = b.Pkg().Path()
	}
	if !c.samePos(a.Pos(), b.Pos()) || a.Name() != b.Name() || pa != pb || c.typeString(a.Type()) != c.typeString(b.Type()) {
		return false
	}
	switch a := a.(type) {
	case *types.PkgName:
		b, ok := b.(*types.PkgName)
		return ok && a.Imported().Path() == b.Imported().Path()
	case *types.Const:
		_, ok := b.(*types.Const)
		return ok
	case *types.TypeName:
		_, ok := b.(*types.TypeName)
		return ok
	case *types.Var:
		_, ok := b.(*types.Var)
		return ok
	case *types.Func:
		_, ok := b.(*types.Func)
		return ok
	case *types.Label:
		_, ok := b.(*types.Label)
		return ok
	case *types.Builtin:
		_, ok := b.(*types.Builtin)
		return ok
	case *types.Nil:
		_, ok := b.(*types.Nil)
		return ok
	}
	return false
}

func (c *diffCtx) sameSelection(a, b *types.Selection) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Kind() == b.Kind() && a.Indirect() == b.Indirect() && slices.Equal(a.Index(), b.Index()) &&
		c.sameObject(a.Obj(), b.Obj()) && c.typeString(a.Recv()) == c.typeString(b.Recv()) && c.typeString(a.Type()) == c.typeString(b.Type())
}

// DeclName names a declaration Differs returned, as the scopes are named: a
// function or a method, "var:" and a variable's first name, "type:" and a
// type's name.
func DeclName(n ast.Node) string {
	switch n := n.(type) {
	case *ast.FuncDecl:
		return funcName(n)
	case *ast.ValueSpec:
		return "var:" + n.Names[0].Name
	case *ast.TypeSpec:
		return "type:" + n.Name.Name
	}
	return ""
}

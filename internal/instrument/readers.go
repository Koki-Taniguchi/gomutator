package instrument

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"sort"
)

// setReaders fills in the readers of the package-level variable scopes.
//
// A variable's initializer runs once, during package initialization, so its
// mutants are reached before any test starts. A test can only observe such a
// mutant by reading the variable, or a variable initialized from it, which
// means running one of the package's functions that refer to it. The scope is
// left non-local (all tests then count as covering) when one of those
// variables is exported: code outside the package could read it; or when the
// initializer of one of them does more than make its value (quiet): a call
// can store the value elsewhere, and a panic stops every test.
func setReaders(pkg *Package, cs []*collector) {
	top := pkg.Types.Scope()
	keyOf := map[ast.Node]string{}
	refs := map[*types.Var][]ast.Node{} // variable -> declarations referring to it
	for _, c := range cs {
		for i, d := range c.decls {
			keyOf[d] = c.scopes[i].Key
			seen := map[*types.Var]bool{}
			ast.Inspect(d, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				if v, ok := pkg.Info.Uses[id].(*types.Var); ok && v.Parent() == top && !seen[v] {
					seen[v] = true
					refs[v] = append(refs[v], d)
				}
				return true
			})
		}
	}
	for _, c := range cs {
		for i, d := range c.decls {
			vs, ok := d.(*ast.ValueSpec)
			if !ok {
				continue
			}
			var queue []*types.Var
			for _, id := range vs.Names {
				if v, ok := pkg.Info.Defs[id].(*types.Var); ok {
					queue = append(queue, v)
				}
			}
			local := quiet(pkg.Info, vs.Values)
			readers := map[string]bool{}
			seen := map[*types.Var]bool{}
			var vars []string
			for len(queue) > 0 {
				v := queue[0]
				queue = queue[1:]
				if seen[v] {
					continue
				}
				seen[v] = true
				if v.Exported() {
					local = false
					break
				}
				if v.Name() != "_" {
					vars = append(vars, v.Name())
				}
				for _, r := range refs[v] {
					switch r := r.(type) {
					case *ast.FuncDecl:
						readers[keyOf[r]] = true
					case *ast.ValueSpec:
						local = local && quiet(pkg.Info, r.Values)
						for _, id := range r.Names {
							if w, ok := pkg.Info.Defs[id].(*types.Var); ok {
								queue = append(queue, w)
							}
						}
					}
				}
			}
			if !local {
				continue
			}
			sc := &c.scopes[i]
			sc.Local = true
			for k := range readers {
				sc.Readers = append(sc.Readers, k)
			}
			sort.Strings(sc.Readers)
			sort.Strings(vars)
			sc.Vars = vars
		}
	}
}

// quiet reports whether evaluating the initializers es does nothing but make
// their values: no call (but a conversion of a basic value, len and cap), no
// receive, nothing that can panic, once mutated too (an index or a slice of
// what is not a map, a type assertion, a dereference, an integer division,
// multiplication or shift by a variable, a comparison of values that are not
// basic). Function literals are not run by it.
func quiet(info *types.Info, es []ast.Expr) bool {
	ok := true
	for _, e := range es {
		ast.Inspect(e, func(n ast.Node) bool {
			x, isExpr := n.(ast.Expr)
			if !ok || !isExpr {
				return ok
			}
			if tv := info.Types[x]; tv.IsType() || tv.Value != nil {
				return false // a type, or a constant: nothing runs
			}
			switch x := x.(type) {
			case *ast.FuncLit:
				return false
			case *ast.CallExpr:
				ok = conversionOfBasic(info, x) || isBuiltin(info, x.Fun, "len", "cap")
			case *ast.IndexExpr:
				_, isMap := info.TypeOf(x.X).Underlying().(*types.Map)
				ok = isMap
			case *ast.SliceExpr, *ast.TypeAssertExpr, *ast.StarExpr:
				ok = false
			case *ast.UnaryExpr:
				ok = x.Op != token.ARROW
			case *ast.BinaryExpr:
				switch x.Op {
				case token.QUO, token.REM, token.MUL: // a mutant divides by what multiplies
					ok = info.Types[x.Y].Value != nil || !isInteger(info.TypeOf(x))
				case token.SHL, token.SHR:
					ok = info.Types[x.Y].Value != nil
				case token.EQL, token.NEQ:
					ok = underBasic(info.TypeOf(x.X)) != nil && underBasic(info.TypeOf(x.Y)) != nil
				}
			}
			return ok
		})
	}
	return ok
}

func conversionOfBasic(info *types.Info, call *ast.CallExpr) bool {
	return info.Types[call.Fun].IsType() && len(call.Args) == 1 && underBasic(info.TypeOf(call.Args[0])) != nil
}

func isBuiltin(info *types.Info, fun ast.Expr, names ...string) bool {
	id, ok := ast.Unparen(fun).(*ast.Ident)
	if !ok {
		return false
	}
	b, ok := info.Uses[id].(*types.Builtin)
	return ok && slices.Contains(names, b.Name())
}

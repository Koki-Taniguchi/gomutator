package instrument

import (
	"go/ast"
	"go/types"
	"sort"
)

// setReaders fills in the readers of the package-level variable scopes.
//
// A variable's initializer runs once, during package initialization, so its
// mutants are reached before any test starts. A test can only observe such a
// mutant by reading the variable, or a variable initialized from it, which
// means running one of the package's functions that refer to it. The scope is
// left non-local (all tests then count as covering) when one of those
// variables is exported: code outside the package could read it.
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
			local := true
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

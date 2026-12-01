package instrument

import (
	"go/token"
	"go/types"
	"iter"
	"strings"
)

// typeExpr returns Go source for t that is valid at pos in the current file,
// or false when t cannot be written there (an unexported type of another
// package, a shadowed name, an untyped nil, a tuple, ...). Packages that are
// not imported under a usable name get an alias import: needs are their
// paths.
func (c *collector) typeExpr(t types.Type, pos token.Pos) (s string, needs []string, ok bool) {
	t = types.Default(t) // an untyped nil stays untyped: not nameable
	if !c.nameable(t, pos) {
		return "", nil, false
	}
	s = types.TypeString(t, func(p *types.Package) string {
		if p == c.pkg.Types {
			return ""
		}
		name, alias := c.pkgName(p, pos)
		if alias {
			needs = append(needs, p.Path())
		}
		return name
	})
	return s, needs, true
}

// nameable reports whether t can be written at pos. A type refers to itself
// only through a name, which ends the walk.
func (c *collector) nameable(t types.Type, pos token.Pos) bool {
	switch t := t.(type) {
	case *types.Basic:
		if t.Info()&types.IsUntyped != 0 {
			return false
		}
		if t.Kind() == types.UnsafePointer {
			return true // unsafe.Pointer, of a package
		}
		// The predeclared name, unless a declaration hides it there.
		_, o := c.scopeAt(pos).LookupParent(t.Name(), pos)
		return o == types.Universe.Lookup(t.Name())
	case *types.Alias:
		return c.objNameable(t.Obj(), pos) && c.allNameable(t.TypeArgs().Types(), pos)
	case *types.Named:
		return c.objNameable(t.Obj(), pos) && c.allNameable(t.TypeArgs().Types(), pos)
	case *types.TypeParam:
		_, obj := c.scopeAt(pos).LookupParent(t.Obj().Name(), pos)
		return obj == t.Obj()
	case *types.Pointer:
		return c.nameable(t.Elem(), pos)
	case *types.Slice:
		return c.nameable(t.Elem(), pos)
	case *types.Array:
		return c.nameable(t.Elem(), pos)
	case *types.Chan:
		return c.nameable(t.Elem(), pos)
	case *types.Map:
		return c.nameable(t.Key(), pos) && c.nameable(t.Elem(), pos)
	case *types.Signature:
		for _, tup := range []*types.Tuple{t.Params(), t.Results()} {
			for v := range tup.Variables() {
				if !c.nameable(v.Type(), pos) {
					return false
				}
			}
		}
		return true
	case *types.Struct:
		for f := range t.Fields() {
			if !f.Exported() && f.Pkg() != c.pkg.Types {
				return false
			}
			if !c.nameable(f.Type(), pos) {
				return false
			}
		}
		return true
	case *types.Interface:
		for m := range t.ExplicitMethods() {
			if !m.Exported() && m.Pkg() != c.pkg.Types {
				return false
			}
			if !c.nameable(m.Type(), pos) {
				return false
			}
		}
		for etyp := range t.EmbeddedTypes() {
			if !c.nameable(etyp, pos) {
				return false
			}
		}
		return true
	}
	return false
}

func (c *collector) allNameable(ts iter.Seq[types.Type], pos token.Pos) bool {
	for t := range ts {
		if !c.nameable(t, pos) {
			return false
		}
	}
	return true
}

func (c *collector) objNameable(obj *types.TypeName, pos token.Pos) bool {
	p := obj.Pkg()
	if p == nil || p == c.pkg.Types { // the universe's (error, any) or the package's: by its name
		_, o := c.scopeAt(pos).LookupParent(obj.Name(), pos)
		return o == obj
	}
	if !obj.Exported() || obj.Parent() != p.Scope() {
		return false
	}
	return importable(p.Path(), c.pkg.Types.Path())
}

// importable reports whether a package at from may import path (internal rule).
func importable(path, from string) bool {
	if path == "main" {
		return false
	}
	i := strings.LastIndex(path, "/internal/")
	switch {
	case i >= 0:
	case strings.HasSuffix(path, "/internal"):
		i = len(path) - len("/internal")
	case strings.HasPrefix(path, "internal/") || path == "internal":
		return !strings.Contains(from, ".") // the standard library
	default:
		return true
	}
	parent := path[:i]
	return from == parent || strings.HasPrefix(from, parent+"/")
}

func (c *collector) scopeAt(pos token.Pos) *types.Scope {
	if s := c.pkg.Types.Scope().Innermost(pos); s != nil {
		return s
	}
	return c.pkg.Types.Scope()
}

// pkgName returns a name for p that resolves to p at pos, and whether it is
// an alias to import.
func (c *collector) pkgName(p *types.Package, pos token.Pos) (string, bool) {
	if name, ok := c.imports[p.Path()]; ok {
		// The file's import, unless a declaration hides it there.
		if _, o := c.scopeAt(pos).LookupParent(name, pos); o != nil {
			if _, ok := o.(*types.PkgName); ok {
				return name, false
			}
		}
	}
	alias, ok := c.aliases[p.Path()]
	if !ok {
		alias = c.pfx + "q" + itoa(len(c.aliasOrder))
		c.aliases[p.Path()] = alias
		c.aliasOrder = append(c.aliasOrder, p.Path())
	}
	return alias, true
}

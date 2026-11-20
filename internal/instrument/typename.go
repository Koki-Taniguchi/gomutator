package instrument

import (
	"go/token"
	"go/types"
	"strings"
)

// typeExpr returns Go source for t that is valid at pos in the current file,
// or false when t cannot be written there (an unexported type of another
// package, a shadowed name, an untyped nil, a tuple, ...). Packages that are
// not imported under a usable name get an alias import; their paths are
// appended to c.needs.
func (c *collector) typeExpr(t types.Type, pos token.Pos) (string, bool) {
	if b, ok := t.(*types.Basic); ok && b.Info()&types.IsUntyped != 0 {
		if b.Kind() == types.UntypedNil {
			return "", false
		}
		t = types.Default(t)
	}
	if !c.nameable(t, pos, map[types.Type]bool{}) {
		return "", false
	}
	s := types.TypeString(t, func(p *types.Package) string {
		if p == c.pkg.Types {
			return ""
		}
		return c.pkgName(p, pos)
	})
	return s, true
}

func (c *collector) nameable(t types.Type, pos token.Pos, seen map[types.Type]bool) bool {
	if seen[t] {
		return true
	}
	seen[t] = true
	switch t := t.(type) {
	case *types.Basic:
		return t.Info()&types.IsUntyped == 0
	case *types.Alias:
		if !c.objNameable(t.Obj(), pos) {
			return false
		}
		if args := t.TypeArgs(); args != nil {
			for i := 0; i < args.Len(); i++ {
				if !c.nameable(args.At(i), pos, seen) {
					return false
				}
			}
		}
		return true
	case *types.Named:
		if !c.objNameable(t.Obj(), pos) {
			return false
		}
		if args := t.TypeArgs(); args != nil {
			for i := 0; i < args.Len(); i++ {
				if !c.nameable(args.At(i), pos, seen) {
					return false
				}
			}
		}
		return true
	case *types.TypeParam:
		_, obj := c.scopeAt(pos).LookupParent(t.Obj().Name(), pos)
		return obj == t.Obj()
	case *types.Pointer:
		return c.nameable(t.Elem(), pos, seen)
	case *types.Slice:
		return c.nameable(t.Elem(), pos, seen)
	case *types.Array:
		return c.nameable(t.Elem(), pos, seen)
	case *types.Chan:
		return c.nameable(t.Elem(), pos, seen)
	case *types.Map:
		return c.nameable(t.Key(), pos, seen) && c.nameable(t.Elem(), pos, seen)
	case *types.Signature:
		for _, tup := range []*types.Tuple{t.Params(), t.Results()} {
			for i := 0; i < tup.Len(); i++ {
				if !c.nameable(tup.At(i).Type(), pos, seen) {
					return false
				}
			}
		}
		return true
	case *types.Struct:
		for i := 0; i < t.NumFields(); i++ {
			f := t.Field(i)
			if !f.Exported() && f.Pkg() != c.pkg.Types {
				return false
			}
			if !c.nameable(f.Type(), pos, seen) {
				return false
			}
		}
		return true
	case *types.Interface:
		for i := 0; i < t.NumExplicitMethods(); i++ {
			m := t.ExplicitMethod(i)
			if !m.Exported() && m.Pkg() != c.pkg.Types {
				return false
			}
			if !c.nameable(m.Type(), pos, seen) {
				return false
			}
		}
		for i := 0; i < t.NumEmbeddeds(); i++ {
			if !c.nameable(t.EmbeddedType(i), pos, seen) {
				return false
			}
		}
		return true
	}
	return false
}

func (c *collector) objNameable(obj *types.TypeName, pos token.Pos) bool {
	p := obj.Pkg()
	if p == nil {
		return true // universe: error, comparable, any
	}
	if p == c.pkg.Types {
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
		return !strings.Contains(from, ".") || strings.HasPrefix(from, "internal")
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

// pkgName returns a name for p that resolves to p at pos.
func (c *collector) pkgName(p *types.Package, pos token.Pos) string {
	if name, ok := c.imports[p.Path()]; ok {
		if _, o := c.scopeAt(pos).LookupParent(name, pos); o != nil {
			if pn, ok := o.(*types.PkgName); ok && pn.Imported() == p {
				return name
			}
		}
	}
	alias, ok := c.aliases[p.Path()]
	if !ok {
		alias = c.pfx + "q" + itoa(len(c.aliasOrder))
		c.aliases[p.Path()] = alias
		c.aliasOrder = append(c.aliasOrder, p.Path())
	}
	c.needs = append(c.needs, p.Path())
	return alias
}

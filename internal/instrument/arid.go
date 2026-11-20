package instrument

import (
	"go/ast"
	"go/types"
	"strings"
)

// DefaultAridCallees are the logging calls whose statements are never mutated.
var DefaultAridCallees = []string{"log.*", "log/slog.*", "fmt.Print", "fmt.Printf", "fmt.Println"}

// aridMatcher recognizes logging calls (Google's "arid" nodes): code that
// only logs is not worth mutating, since no test observes it.
type aridMatcher struct {
	exact    map[string]bool
	prefixes []string
}

func newAridMatcher(extra []string) *aridMatcher {
	m := &aridMatcher{exact: map[string]bool{}}
	for _, p := range append(append([]string(nil), DefaultAridCallees...), extra...) {
		if strings.HasSuffix(p, ".*") {
			m.prefixes = append(m.prefixes, strings.TrimSuffix(p, "*"))
		} else {
			m.exact[p] = true
		}
	}
	return m
}

func (m *aridMatcher) match(fn *types.Func) bool {
	if fn.Pkg() == nil {
		return false
	}
	id := fn.Pkg().Path() + "." + fn.Name()
	if recv := fn.Signature().Recv(); recv != nil {
		t := recv.Type()
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		name := "?"
		switch n := types.Unalias(t).(type) {
		case *types.Named:
			name = n.Obj().Name()
		}
		id = fn.Pkg().Path() + "." + name + "." + fn.Name()
	}
	if m.exact[id] {
		return true
	}
	for _, p := range m.prefixes {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	return false
}

func (c *collector) isLoggingCall(call *ast.CallExpr) bool {
	if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
		if b, ok := c.info.Uses[id].(*types.Builtin); ok {
			return b.Name() == "print" || b.Name() == "println"
		}
	}
	fn := c.callee(call)
	if fn == nil {
		return false
	}
	if c.arid.match(fn) {
		return true
	}
	if fn.Pkg() != nil && fn.Pkg().Path() == "fmt" && strings.HasPrefix(fn.Name(), "Fprint") && len(call.Args) > 0 {
		if sel, ok := ast.Unparen(call.Args[0]).(*ast.SelectorExpr); ok {
			if v, ok := c.info.Uses[sel.Sel].(*types.Var); ok && v.Pkg() != nil && v.Pkg().Path() == "os" && (v.Name() == "Stderr" || v.Name() == "Stdout") {
				return true
			}
		}
	}
	return false
}

// aridStmt reports whether s only logs.
func (c *collector) aridStmt(s ast.Stmt) bool {
	switch s := s.(type) {
	case *ast.ExprStmt:
		call, ok := ast.Unparen(s.X).(*ast.CallExpr)
		return ok && c.isLoggingCall(call)
	case *ast.DeferStmt:
		return c.isLoggingCall(s.Call)
	case *ast.GoStmt:
		return c.isLoggingCall(s.Call)
	case *ast.IfStmt:
		return s.Init == nil && c.aridBlock(s.Body) && (s.Else == nil || c.aridStmt(s.Else))
	case *ast.BlockStmt:
		return c.aridBlock(s)
	}
	return false
}

func (c *collector) aridBlock(b *ast.BlockStmt) bool {
	if len(b.List) == 0 {
		return false
	}
	for _, s := range b.List {
		if !c.aridStmt(s) {
			return false
		}
	}
	return true
}

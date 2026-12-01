package instrument

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// DefaultAridCallees are the logging calls whose statements are never
// mutated. Not log's Fatal* and Panic*, which end the program or panic, nor
// what prints to stdout, which is a program's output (and an example's).
var DefaultAridCallees = []string{"log.*", "log/slog.*"}

// aridMatcher recognizes logging calls (Google's "arid" nodes): code that
// only logs is not worth mutating, since no test observes it.
type aridMatcher struct {
	exact    map[string]bool
	prefixes []string
	defaults bool // the built-in logging calls too: print, println, Fprint* to os.Stderr
}

func newAridMatcher(extra []string, defaults bool) *aridMatcher {
	m := &aridMatcher{exact: map[string]bool{}, defaults: defaults}
	patterns := extra
	if defaults {
		patterns = append(slices.Clone(DefaultAridCallees), extra...)
	}
	for _, p := range patterns {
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
	if fn.Pkg().Path() == "log" && (strings.HasPrefix(fn.Name(), "Fatal") || strings.HasPrefix(fn.Name(), "Panic")) {
		return false
	}
	for _, p := range m.prefixes {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	return false
}

func (c *collector) isLoggingCall(call *ast.CallExpr) bool {
	if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && c.arid.defaults {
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
	if c.arid.defaults && fn.Pkg() != nil && fn.Pkg().Path() == "fmt" && strings.HasPrefix(fn.Name(), "Fprint") && len(call.Args) > 0 {
		if sel, ok := ast.Unparen(call.Args[0]).(*ast.SelectorExpr); ok {
			if v, ok := c.info.Uses[sel.Sel].(*types.Var); ok && v.Pkg() != nil && v.Pkg().Path() == "os" && v.Name() == "Stderr" {
				return true
			}
		}
	}
	return false
}

// aridStmt reports whether s only logs, or only feeds logging (logOnly).
func (c *collector) aridStmt(s ast.Stmt) bool {
	return c.feedsLog[s] || c.logs(s)
}

func (c *collector) aridBlock(b *ast.BlockStmt) bool {
	return c.all(b.List, c.aridStmt)
}

// logsAfterInit reports whether an if only logs once its init statement ran
// (if err := f(); err != nil { log }): its side-effect free condition and its
// branches are arid, the init statement is not.
func (c *collector) logsAfterInit(s *ast.IfStmt) bool {
	return s.Init != nil && c.aridBlock(s.Body) && (s.Else == nil || c.aridStmt(s.Else)) && c.sideEffectFree(s.Cond)
}

// logs reports whether s only makes logging calls.
func (c *collector) logs(s ast.Stmt) bool {
	switch s := s.(type) {
	case *ast.ExprStmt:
		call, ok := ast.Unparen(s.X).(*ast.CallExpr)
		return ok && c.isLoggingCall(call)
	case *ast.DeferStmt:
		return c.isLoggingCall(s.Call)
	case *ast.GoStmt:
		return c.isLoggingCall(s.Call)
	case *ast.IfStmt:
		return s.Init == nil && c.all(s.Body.List, c.logs) && (s.Else == nil || c.logs(s.Else))
	case *ast.BlockStmt:
		return c.all(s.List, c.logs)
	}
	return false
}

// all reports whether list is not empty and every statement satisfies is.
func (c *collector) all(list []ast.Stmt, is func(ast.Stmt) bool) bool {
	for _, s := range list {
		if !is(s) {
			return false
		}
	}
	return len(list) > 0
}

// logOnly returns the statements of a function body that only feed logging:
// besides the logging statements, assignments of side-effect free values to
// local variables that nothing but such statements reads (counters, sums,
// timings kept for a log line), and ifs, loops and blocks made only of such
// statements. A mutant there could only change what is logged.
func (c *collector) logOnly(body *ast.BlockStmt) map[ast.Stmt]bool {
	vars := map[*types.Var]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if v, ok := c.info.Defs[id].(*types.Var); ok && !v.IsField() {
				vars[v] = true
			}
		}
		return true
	})
	for {
		arid := map[ast.Stmt]bool{}
		memo := map[ast.Stmt]bool{}
		var is func(s ast.Stmt) bool
		is = func(s ast.Stmt) bool {
			if s == nil {
				return true
			}
			if v, ok := memo[s]; ok {
				return v
			}
			memo[s] = c.aridOf(s, vars, is)
			if memo[s] {
				arid[s] = true
			}
			return memo[s]
		}
		ast.Inspect(body, func(n ast.Node) bool {
			if s, ok := n.(ast.Stmt); ok {
				is(s)
			}
			return true
		})
		// A variable read or written anywhere outside those statements matters.
		changed := false
		ast.Inspect(body, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			v, ok := c.info.Uses[id].(*types.Var)
			if !ok || !vars[v] {
				return true
			}
			for s := range arid {
				if s.Pos() <= id.Pos() && id.End() <= s.End() {
					return true
				}
			}
			delete(vars, v)
			changed = true
			return true
		})
		if !changed {
			return arid
		}
	}
}

// aridOf reports whether s only logs or only sets the variables vars, given
// is for its inner statements.
func (c *collector) aridOf(s ast.Stmt, vars map[*types.Var]bool, is func(ast.Stmt) bool) bool {
	own := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		if !ok {
			return false
		}
		if id.Name == "_" {
			return true
		}
		v, _ := c.info.ObjectOf(id).(*types.Var)
		return v != nil && vars[v]
	}
	free := func(e ast.Expr) bool { return e == nil || c.sideEffectFree(e) }
	all := func(list []ast.Stmt) bool { return c.all(list, is) }
	switch s := s.(type) {
	case *ast.ExprStmt, *ast.DeferStmt, *ast.GoStmt:
		return c.logs(s)
	case *ast.AssignStmt:
		for _, e := range s.Lhs {
			if !own(e) {
				return false
			}
		}
		for _, e := range s.Rhs {
			if !free(e) {
				return false
			}
		}
		return true
	case *ast.IncDecStmt:
		return own(s.X)
	case *ast.DeclStmt:
		g, ok := s.Decl.(*ast.GenDecl)
		if !ok || g.Tok != token.VAR {
			return false
		}
		for _, sp := range g.Specs {
			vs := sp.(*ast.ValueSpec)
			for _, n := range vs.Names {
				if !own(n) {
					return false
				}
			}
			for _, e := range vs.Values {
				if !free(e) {
					return false
				}
			}
		}
		return true
	case *ast.IfStmt:
		// An if around logging calls only is arid whatever its condition.
		return c.logs(s) || is(s.Init) && free(s.Cond) && all(s.Body.List) && is(s.Else)
	case *ast.ForStmt:
		return is(s.Init) && free(s.Cond) && is(s.Post) && all(s.Body.List)
	case *ast.RangeStmt:
		return (s.Key == nil || own(s.Key)) && (s.Value == nil || own(s.Value)) && free(s.X) && all(s.Body.List)
	case *ast.BlockStmt:
		return all(s.List)
	}
	return false
}

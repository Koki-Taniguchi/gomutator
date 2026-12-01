package instrument

import (
	"go/ast"
	"go/types"
	"strconv"
	"strings"
)

// fastPaths gives every function with mutants an uninstrumented copy (its
// twin) and returns their declarations, to be appended to the file. The
// function's entry calls the twin unless the active mutant is one of its own,
// so that a mutant run executes instrumented code only in the function that
// holds the mutant. live are sorted by their start.
func (c *collector) fastPaths(live []*site) string {
	// A copy, at the end of the file, gets its body's position from a line
	// directive (/*line :L:C*/) that keeps the file name of the directive
	// before it: in a file with //line directives, not the original's.
	for _, g := range c.file.AST.Comments {
		for _, cm := range g.List {
			if strings.HasPrefix(cm.Text, "//line ") || strings.HasPrefix(cm.Text, "/*line ") {
				return ""
			}
		}
	}
	var out strings.Builder
	for _, s := range live {
		if s.kind != skEntry || s.fn == nil {
			continue
		}
		from, to := c.fileOff(s.fn.Body.Lbrace), c.fileOff(s.fn.Body.Rbrace)
		lo, hi := -1, -1
		for _, t := range startingIn(live, from+1, to) {
			if len(t.mutants) == 0 {
				continue
			}
			if lo < 0 || t.first < lo {
				lo = t.first
			}
			hi = max(hi, t.first+len(t.mutants))
		}
		if lo < 0 {
			continue
		}
		decl, call := c.twin(s.fn, c.pfx+"T"+c.tag+"_"+strconv.Itoa(s.probe))
		s.lo, s.hi, s.twinCall = lo, hi, call
		out.WriteString(decl)
	}
	return out.String()
}

// twin returns the declaration of an uninstrumented copy of d named name and
// the statement that returns its result, or none ("" and "") when the copy
// would differ in a way a test can see: a type-parameterized function or receiver, a
// directive, an unnamed parameter, a direct recover (it only works in the
// deferred function itself), or a frame a reader of the stack sees by name
// (framesSeen: the copy is another function).
func (c *collector) twin(d *ast.FuncDecl, name string) (decl, call string) {
	if d.Type.TypeParams != nil || d.Recv == nil && (d.Name.Name == "init" || d.Name.Name == "main") || c.framed[c.info.Defs[d.Name]] {
		return "", ""
	}
	if d.Doc != nil {
		for _, cm := range d.Doc.List {
			if strings.HasPrefix(cm.Text, "//go:") {
				return "", ""
			}
		}
	}
	src := func(n ast.Node) string { return string(c.file.Src[c.fileOff(n.Pos()):c.fileOff(n.End())]) }
	body := src(d.Body)
	if strings.Contains(body, "recover(") {
		return "", ""
	}
	if d.Recv != nil {
		t := d.Recv.List[0].Type
		if st, ok := t.(*ast.StarExpr); ok {
			t = st.X
		}
		switch ast.Unparen(t).(type) {
		case *ast.IndexExpr, *ast.IndexListExpr:
			return "", ""
		}
	}
	var params, args []string
	add := func(fl *ast.FieldList) bool {
		if fl == nil {
			return true
		}
		for _, f := range fl.List {
			if len(f.Names) == 0 {
				return false
			}
			for _, id := range f.Names {
				if id.Name == "_" {
					return false
				}
				params = append(params, id.Name+" "+src(f.Type))
				arg := id.Name
				if _, ok := f.Type.(*ast.Ellipsis); ok {
					arg += "..."
				}
				args = append(args, arg)
			}
		}
		return true
	}
	if !add(d.Recv) || !add(d.Type.Params) {
		return "", ""
	}
	results := ""
	if d.Type.Results != nil {
		results = " " + src(d.Type.Results)
	}
	// The body keeps its source positions: line numbers in panics are those
	// of the original.
	p := c.pkg.Fset.Position(d.Body.Lbrace)
	decl = "\nfunc " + name + "(" + strings.Join(params, ", ") + ")" + results +
		" /*line :" + strconv.Itoa(p.Line) + ":" + strconv.Itoa(p.Column) + "*/" + body + "\n"
	call = name + "(" + strings.Join(args, ", ") + ")"
	if d.Type.Results == nil {
		return decl, call + "; return"
	}
	return decl, "return " + call
}

// framesSeen returns the package's functions from which a reader of the
// stack (runtime.Caller, Callers, Stack; runtime/debug.Stack, PrintStack)
// is reached through the package's own functions: it sees their frames, and
// a copy's is another function's. A reference counts as a call. One of
// them, or a reader, referred to as a value (var via = where) may be called
// through any function value: then so may every function that calls one
// (a variable, a field, a parameter). Calls through an interface, and frames
// a function of another package reads (a logger's source), are not followed.
func framesSeen(pkg *Package) map[types.Object]bool {
	callers := map[types.Object][]types.Object{} // a function -> the package's functions that refer to it
	seen := map[types.Object]bool{}
	valued := map[types.Object]bool{} // functions referred to other than as the one called
	byValue := false                  // a reader, or a function on the way to one, is a value
	var dynamic []types.Object        // functions that call a function value
	var queue []types.Object
	mark := func(fn types.Object) {
		if !seen[fn] {
			seen[fn] = true
			queue = append(queue, fn)
		}
	}
	walk := func() {
		for len(queue) > 0 {
			g := queue[0]
			queue = queue[1:]
			for _, fn := range callers[g] {
				mark(fn)
			}
		}
	}
	for _, f := range pkg.Files {
		callees := map[*ast.Ident]bool{}
		ast.Inspect(f.AST, func(n ast.Node) bool { // a call before its callee
			switch n := n.(type) {
			case *ast.CallExpr:
				if id := callee(n.Fun); id != nil {
					callees[id] = true
				}
			case *ast.Ident:
				if g, ok := pkg.Info.Uses[n].(*types.Func); ok && !callees[n] {
					valued[g.Origin()] = true
					byValue = byValue || readsFrames(g)
				}
			}
			return true
		})
		for _, d := range f.AST.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn := pkg.Info.Defs[fd.Name]
			calls := false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && !calls && callsValue(pkg.Info, call) {
					calls = true
					dynamic = append(dynamic, fn)
				}
				id, _ := n.(*ast.Ident)
				g, ok := pkg.Info.Uses[id].(*types.Func)
				switch {
				case !ok:
				case readsFrames(g):
					mark(fn)
				case g.Pkg() == pkg.Types:
					callers[g.Origin()] = append(callers[g.Origin()], fn)
				}
				return true
			})
		}
	}
	walk()
	for fn := range seen {
		byValue = byValue || valued[fn]
	}
	if byValue {
		for _, fn := range dynamic {
			mark(fn)
		}
		walk()
	}
	return seen
}

// callee returns the name of the function a call's fun calls, if any: f,
// pkg.F, x.M, f[T].
func callee(fun ast.Expr) *ast.Ident {
	switch e := ast.Unparen(fun).(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	case *ast.IndexExpr:
		return callee(e.X)
	case *ast.IndexListExpr:
		return callee(e.X)
	}
	return nil
}

// callsValue reports whether call calls a function value (a variable, a
// field, a parameter, a call's result): not a function or method by name, a
// function literal, a conversion or a builtin.
func callsValue(info *types.Info, call *ast.CallExpr) bool {
	fun := ast.Unparen(call.Fun)
	if tv := info.Types[fun]; tv.IsType() || tv.IsBuiltin() {
		return false
	}
	if _, ok := fun.(*ast.FuncLit); ok {
		return false
	}
	_, ok := info.Uses[callee(fun)].(*types.Func)
	return !ok
}

// readsFrames reports whether f reads the stack, with the functions' names.
func readsFrames(f *types.Func) bool {
	if f.Pkg() == nil {
		return false // a method of error
	}
	switch f.Pkg().Path() + "." + f.Name() {
	case "runtime.Caller", "runtime.Callers", "runtime.Stack", "runtime/debug.Stack", "runtime/debug.PrintStack":
		return true
	}
	return false
}

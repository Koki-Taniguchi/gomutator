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
	// before it: in a file with line directives, not the original's.
	for _, g := range c.file.AST.Comments {
		for _, cm := range g.List {
			if lineDirective(c.file.Src, c.fileOff(cm.Pos())) {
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
	// A call of the builtin recover, however it is written (recover (),
	// recover/* x */()), a literal's too; not of a function named so.
	recovers := false
	ast.Inspect(d.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			id, _ := ast.Unparen(call.Fun).(*ast.Ident)
			if b, ok := c.info.Uses[id].(*types.Builtin); ok && b.Name() == "recover" {
				recovers = true
			}
		}
		return !recovers
	})
	if recovers {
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

// framesSeen returns the package's functions whose frames a reader of the
// stack (runtime.Caller, Callers, Stack; runtime/debug.Stack, PrintStack)
// may see, which a copy changes (another name, a frame more): those from
// which one is reached through the package's own functions, and those that
// call a function value (a variable, a field, a parameter, a call's
// result), an interface method or reflect's Call, which may hold a reader
// the package's files do not show (a function of another package, one a
// test sets); and every function that refers to one of them (a reference
// counts as a call), whose frame such a reader sees further up. A function
// of another package called by its name is not followed (a logger's
// source).
func framesSeen(pkg *Package) map[types.Object]bool {
	callers := map[types.Object][]types.Object{} // a function -> the package's functions that refer to it
	seen := map[types.Object]bool{}
	var queue []types.Object
	mark := func(fn types.Object) {
		if !seen[fn] {
			seen[fn] = true
			queue = append(queue, fn)
		}
	}
	for _, f := range pkg.Files {
		for _, d := range f.AST.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			fn := pkg.Info.Defs[fd.Name]
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok && callsValue(pkg.Info, call) {
					mark(fn)
				}
				if rs, ok := n.(*ast.RangeStmt); ok && rangesFunc(pkg.Info, rs.X) && callsValueExpr(pkg.Info, rs.X) {
					mark(fn)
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
	for len(queue) > 0 {
		g := queue[0]
		queue = queue[1:]
		for _, fn := range callers[g] {
			mark(fn)
		}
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

// callsValue reports whether call calls a function it does not name: a
// function value (a variable, a field, a parameter, a call's result), an
// interface's method, or what reflect's Call calls. Not a function or a
// concrete method by name, a function literal, a conversion or a builtin.
func callsValue(info *types.Info, call *ast.CallExpr) bool {
	return callsValueExpr(info, call.Fun)
}

func callsValueExpr(info *types.Info, fun ast.Expr) bool {
	fun = ast.Unparen(fun)
	if tv := info.Types[fun]; tv.IsType() || tv.IsBuiltin() {
		return false
	}
	if _, ok := fun.(*ast.FuncLit); ok {
		return false
	}
	f, ok := info.Uses[callee(fun)].(*types.Func)
	if !ok {
		return true
	}
	if recv := f.Type().(*types.Signature).Recv(); recv != nil && types.IsInterface(recv.Type()) {
		return true
	}
	if f.Pkg() != nil && f.Pkg().Path() == "reflect" && (f.Name() == "Call" || f.Name() == "CallSlice") {
		return true
	}
	return false
}

// rangesFunc reports whether x in a range statement has a function type (or a
// type parameter whose type set includes one), so ranging over it invokes x.
func rangesFunc(info *types.Info, x ast.Expr) bool {
	t := info.TypeOf(x)
	if t == nil {
		return false
	}
	if _, ok := t.Underlying().(*types.Signature); ok {
		return true
	}
	if tp, ok := types.Unalias(t).(*types.TypeParam); ok {
		if iface, ok := tp.Constraint().Underlying().(*types.Interface); ok {
			s := typeSetOf(iface, typeSets{})
			for _, tm := range s.terms {
				if _, ok := tm.typ.Underlying().(*types.Signature); ok {
					return true
				}
			}
		}
	}
	return false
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

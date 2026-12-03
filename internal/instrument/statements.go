package instrument

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
)

// Statement mutators: AssignmentStatement removes an assignment,
// BlockStatement the body of an else, a case or a range loop, LoopControl
// swaps break and continue, ErrorReturn returns nil for the error,
// NumberLiteral moves an integer literal by one, and NamedConstant replaces
// the use of a constant with a literal.

// terminalStmts returns the statements that must stay terminating: the last
// statement of a function with results and, through blocks, branches and
// clauses, the last statements inside it. Wrapping one of their bodies in a
// switch, or adding a break to such a for, leaves the function without a
// final return, an error the compiler reports at the closing brace, outside
// any site.
func terminalStmts(root ast.Node) map[ast.Stmt]bool {
	set := map[ast.Stmt]bool{}
	var mark func(list []ast.Stmt)
	mark = func(list []ast.Stmt) {
		if len(list) == 0 {
			return
		}
		s := list[len(list)-1]
		set[s] = true
		for l, ok := s.(*ast.LabeledStmt); ok; l, ok = s.(*ast.LabeledStmt) {
			s = l.Stmt
			set[s] = true
		}
		switch s := s.(type) {
		case *ast.BlockStmt:
			mark(s.List)
		case *ast.IfStmt:
			mark(s.Body.List)
			if s.Else != nil {
				mark([]ast.Stmt{s.Else})
			}
		case *ast.SwitchStmt:
			for _, cl := range s.Body.List {
				mark(cl.(*ast.CaseClause).Body)
			}
		case *ast.TypeSwitchStmt:
			for _, cl := range s.Body.List {
				mark(cl.(*ast.CaseClause).Body)
			}
		case *ast.SelectStmt:
			for _, cl := range s.Body.List {
				mark(cl.(*ast.CommClause).Body)
			}
		}
	}
	ast.Inspect(root, func(n ast.Node) bool {
		switch f := n.(type) {
		case *ast.FuncDecl:
			if f.Body != nil && f.Type.Results.NumFields() > 0 {
				mark(f.Body.List)
			}
		case *ast.FuncLit:
			if f.Type.Results.NumFields() > 0 {
				mark(f.Body.List)
			}
		}
		return true
	})
	return set
}

// assignmentRemoval removes an assignment with =.
func (c *collector) assignmentRemoval(s *ast.AssignStmt) {
	if !c.inList() {
		return
	}
	blank := true
	for _, l := range s.Lhs {
		if id, ok := ast.Unparen(l).(*ast.Ident); !ok || id.Name != "_" {
			blank = false
		}
	}
	if blank {
		return
	}
	st := c.newSite(skRemove, s)
	c.addVariants(st, s, nil, variant{mutator: "AssignmentStatement", display: "(removed)"})
}

// blockRemoval removes the statements list of node (an else block, a range
// loop's body, a case clause), whose statement owner must not stay
// terminating. display is the node without the statements.
func (c *collector) blockRemoval(list []ast.Stmt, node ast.Node, owner ast.Stmt, display string) {
	if len(list) == 0 || c.terminal[owner] || c.all(list, c.aridStmt) {
		return
	}
	for _, st := range list {
		switch st := st.(type) {
		case *ast.LabeledStmt:
			return // a goto from outside could not jump into the new block
		case *ast.BranchStmt:
			if st.Tok == token.FALLTHROUGH {
				return // must stay the clause's last statement
			}
		}
	}
	s := c.newSite(skRemove, node)
	s.start, s.end = c.fileOff(list[0].Pos()), c.fileOff(list[len(list)-1].End())
	c.addVariants(s, node, nil, variant{mutator: "BlockStatement", display: display})
}

// clauseHeader is "case x, y:" or "default:".
func (c *collector) clauseHeader(colon token.Pos, clause ast.Node) string {
	return strings.Join(strings.Fields(string(c.file.Src[c.fileOff(clause.Pos()):c.fileOff(colon)+1])), " ")
}

// loopControl swaps an unlabeled break and continue of the innermost loop.
func (c *collector) loopControl(s *ast.BranchStmt) {
	// Unlabeled, it is a break or continue, or a fallthrough, which is in a
	// switch (a goto has a label).
	if s.Label != nil || !c.inList() {
		return
	}
	// The innermost loop, or for a break a switch or select: there is one in
	// the function (Go does not compile a break or continue outside them).
	var loop ast.Stmt
	inSwitch := false
search:
	for _, p := range slices.Backward(c.parents) {
		switch p := p.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			loop = p.(ast.Stmt)
			break search
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			if s.Tok != token.CONTINUE {
				return // break leaves a switch or select there; fallthrough is a switch's
			}
			inSwitch = true // a continue's break would leave it, not the loop
		case *ast.FuncLit:
			return
		}
	}
	to := token.CONTINUE
	if s.Tok == token.CONTINUE {
		to = token.BREAK
		// A function's final statement terminates: a loop there is a for
		// without a condition, and a break of it would end it.
		if !inSwitch && c.terminal[loop] {
			return
		}
	}
	st := c.newSite(skBranch, s)
	st.op, st.orig = to, s.Tok
	c.addVariants(st, s, nil, variant{mutator: "LoopControl", display: to.String()})
}

// enclosingSig returns the signature of the innermost function c is in.
func (c *collector) enclosingSig() *types.Signature {
	for i := 0; ; i++ {
		p := c.parent(i)
		if p == nil {
			return c.fnSig
		}
		if lit, ok := p.(*ast.FuncLit); ok {
			sig, _ := c.info.TypeOf(lit).(*types.Signature)
			return sig
		}
	}
}

// errorReturn returns nil instead of the error of a return statement.
func (c *collector) errorReturn(s *ast.ReturnStmt) {
	// A return is never a simple statement (the init of an if): it is in a
	// list.
	if len(s.Results) == 0 || c.multiline(s) {
		return
	}
	// A return is inside a function: there is a signature.
	sig := c.enclosingSig()
	if sig.Results().Len() != len(s.Results) { // return f(), f's results
		return
	}
	res := sig.Results()
	last := s.Results[len(s.Results)-1]
	if !types.Identical(res.At(res.Len()-1).Type(), types.Universe.Lookup("error").Type()) || c.info.Types[last].IsNil() {
		return
	}
	st := c.newSite(skReturn, s)
	var parts []string
	for _, r := range s.Results[:len(s.Results)-1] {
		st.ops = append(st.ops, c.operand(r))
		parts = append(parts, c.text(r))
	}
	repl := c.srcOf(s.Pos(), last.Pos()) + "nil" + c.srcOf(last.End(), s.End())
	if c.dropsOnlyUse(last, nil) {
		repl = "if " + c.boolLit(s.Pos(), false) + " { _ = " + code(c.src(last)) + " }; " + repl
	}
	c.addVariants(st, s, nil, variant{mutator: "ErrorReturn", display: "return " + strings.Join(append(parts, "nil"), ", "), repl: repl})
}

// numberVariants moves an integer literal by one, within its type, except
// where the number is a size hint (the capacity of make), must stay constant
// (an array literal's index) or is a file permission (one bit more or less
// is noise to a test).
func (c *collector) numberVariants(e ast.Expr, tv types.TypeAndValue) []variant {
	// An integer constant's named type is of a package (none of the
	// universe's is an integer).
	if n, ok := types.Unalias(tv.Type).(*types.Named); ok && n.Obj().Pkg().Path()+"."+n.Obj().Name() == "io/fs.FileMode" {
		return nil
	}
	switch p := c.parent(0).(type) {
	case *ast.CallExpr:
		// make's first argument is a type: e is a size. (A callee that is
		// no identifier uses nothing.)
		id, _ := ast.Unparen(p.Fun).(*ast.Ident)
		if b, ok := c.info.Uses[id].(*types.Builtin); ok && b.Name() == "make" {
			_, isMap := c.info.TypeOf(p.Args[0]).Underlying().(*types.Map)
			if isMap || len(p.Args) == 3 && p.Args[2] == e {
				return nil
			}
		}
	case *ast.KeyValueExpr:
		if p.Key == e {
			return nil
		}
	}
	var vs []variant
	for _, d := range []int64{1, -1} {
		v := constant.BinaryOp(tv.Value, token.ADD, constant.MakeInt64(d))
		if fits(v, tv.Type) {
			vs = append(vs, variant{mutator: "NumberLiteral", display: v.ExactString(), text: v.ExactString()})
		}
	}
	return vs
}

// namedConstant replaces the use of a constant the module declares as
// NumberLiteral, StringLiteral or BooleanLiteral would replace its value
// written as a literal. Constants of other modules (time.Second,
// http.StatusOK) are left as they are.
func (c *collector) namedConstant(e ast.Expr, obj *types.Const, tv types.TypeAndValue) []variant {
	mod := c.opts.Module
	if obj.Pkg() == nil || mod == "" || obj.Pkg().Path() != mod && !strings.HasPrefix(obj.Pkg().Path(), mod+"/") {
		return nil
	}
	var vs []variant
	switch tv.Value.Kind() {
	case constant.Int:
		vs = c.numberVariants(e, tv)
	case constant.String:
		if c.messageArg(e) {
			return nil
		}
		to := `""`
		if constant.StringVal(tv.Value) == "" {
			to = `"gomutator"`
		}
		vs = []variant{{display: to, text: to}}
	case constant.Bool:
		val := !constant.BoolVal(tv.Value)
		vs = []variant{{display: strconv.FormatBool(val), text: c.boolLit(e.Pos(), val)}}
	}
	for i := range vs {
		vs[i].mutator = "NamedConstant"
	}
	return vs
}

// besideError reports whether e is returned with an error that is not nil
// (return "", err inside if err != nil): a caller that checks the error does
// not look at e. Beside an error that may be nil (return 0, err after
// err := f()), e is what the caller gets.
func (c *collector) besideError(e ast.Expr) bool {
	ret, ok := c.parent(0).(*ast.ReturnStmt)
	if !ok || c.opts.MutateNoise {
		return false
	}
	// e is one of the results written out: there is one for each of the
	// function's results (return f() has a call, not e).
	sig := c.enclosingSig()
	if sig == c.fnSig && ioCount[c.scopeName[strings.LastIndexByte(c.scopeName, '.')+1:]] {
		return false
	}
	last := ret.Results[len(ret.Results)-1]
	return last != e && isError(sig.Results().At(sig.Results().Len()-1).Type()) && c.notNilError(last)
}

// ioCount are the functions of the io interfaces whose count holds with the
// error (io.Reader: n bytes read, then io.EOF).
var ioCount = map[string]bool{"Read": true, "ReadAt": true, "Write": true, "WriteAt": true, "WriteString": true, "ReadFrom": true, "WriteTo": true}

func isError(t types.Type) bool {
	return types.Identical(t, types.Universe.Lookup("error").Type())
}

// notNilError reports whether the error x, returned by the return statement
// that is c's innermost parent, is not nil: a new one (errors.New,
// fmt.Errorf, a composite literal or its address), a package-level variable
// with a value (a sentinel such as io.EOF), or an error made of v returned
// inside if v != nil for an error v (v, fmt.Errorf("...: %w", v)).
func (c *collector) notNilError(x ast.Expr) bool {
	switch x := ast.Unparen(x).(type) {
	case *ast.CompositeLit:
		return true
	case *ast.UnaryExpr:
		if _, ok := ast.Unparen(x.X).(*ast.CompositeLit); ok && x.Op == token.AND {
			return true
		}
	case *ast.CallExpr:
		if fn := c.callee(x); fn != nil { // of a package: the universe has none that returns an error
			if id := fn.Pkg().Path() + "." + fn.Name(); id == "errors.New" || id == "fmt.Errorf" {
				return true
			}
		}
	case *ast.Ident:
		if c.packageVar(x) {
			return true
		}
	case *ast.SelectorExpr:
		if c.packageVar(x.Sel) {
			return true
		}
	}
	for up := 1; ; up++ {
		switch p := c.parent(up).(type) {
		case nil, *ast.FuncDecl, *ast.FuncLit:
			return false
		case *ast.IfStmt:
			if c.parent(up-1) == p.Body && slices.ContainsFunc(c.notNilChecked(p.Cond), func(v ast.Expr) bool { return c.mentions(x, v) }) {
				return true
			}
		}
	}
}

// packageVar reports whether id is a package-level variable that is not
// nil: one of another package (a sentinel such as io.EOF), or one of this
// package declared with a value.
func (c *collector) packageVar(id *ast.Ident) bool {
	v, ok := c.info.Uses[id].(*types.Var)     // the universe has no variables
	if !ok || v.Parent() != v.Pkg().Scope() { // a local variable, or a field
		return false
	}
	if v.Pkg() != c.pkg.Types {
		return true
	}
	if c.valued == nil {
		c.valued = map[*types.Var]bool{}
		for _, f := range c.pkg.Files {
			for _, d := range f.AST.Decls {
				if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.VAR {
					for _, sp := range gd.Specs {
						vs := sp.(*ast.ValueSpec)
						for _, n := range vs.Names {
							w, _ := c.info.Defs[n].(*types.Var) // nil for _: harmless
							c.valued[w] = len(vs.Values) > 0
						}
					}
				}
			}
		}
	}
	return c.valued[v]
}

// notNilChecked returns the errors that cond holds only where they are not
// nil (err != nil, a.Err != nil, or a && with it).
func (c *collector) notNilChecked(cond ast.Expr) []ast.Expr {
	b, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok {
		return nil
	}
	switch b.Op {
	case token.LAND:
		return append(c.notNilChecked(b.X), c.notNilChecked(b.Y)...)
	case token.NEQ:
		x, y := b.X, b.Y
		if c.info.Types[x].IsNil() {
			x, y = y, x
		}
		if !c.info.Types[y].IsNil() || !isError(c.info.TypeOf(x)) {
			return nil
		}
		switch x := ast.Unparen(x).(type) {
		case *ast.Ident, *ast.SelectorExpr:
			return []ast.Expr{x}
		}
	}
	return nil
}

// mentions reports whether e refers to the error v (an operand
// notNilChecked returns).
func (c *collector) mentions(e ast.Expr, v ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if x, ok := n.(ast.Expr); ok && c.sameVar(x, v) {
			found = true
		}
		return true
	})
	return found
}

// sameVar reports whether x and y name the same variable, or the same field
// of one: a.Err is a.Err, not b.Err.
func (c *collector) sameVar(x, y ast.Expr) bool {
	switch x := ast.Unparen(x).(type) {
	case *ast.Ident:
		y, ok := ast.Unparen(y).(*ast.Ident)
		return ok && c.info.Uses[x] != nil && c.info.Uses[x] == c.info.Uses[y]
	case *ast.SelectorExpr:
		y, ok := ast.Unparen(y).(*ast.SelectorExpr)
		return ok && c.info.Uses[x.Sel] == c.info.Uses[y.Sel] && c.sameVar(x.X, y.X)
	}
	return false
}

// notOtherCase drops the variants of a literal in a switch's case list that
// equal another case: the mutant would not be a valid program (a duplicate
// case).
func (c *collector) notOtherCase(e ast.Expr, vs []variant) []variant {
	cl, ok := c.parent(0).(*ast.CaseClause)
	if !ok || !slices.Contains(cl.List, e) {
		return vs
	}
	sw, ok := c.parent(2).(*ast.SwitchStmt)
	if !ok {
		return vs
	}
	var cases []constant.Value
	for _, s := range sw.Body.List {
		for _, x := range s.(*ast.CaseClause).List {
			if v := c.info.Types[x].Value; v != nil {
				cases = append(cases, v)
			}
		}
	}
	var out []variant
	for _, v := range vs {
		x := literalValue(v.text)
		if !slices.ContainsFunc(cases, func(y constant.Value) bool { return sameConst(x, y) }) {
			out = append(out, v)
		}
	}
	return out
}

// literalValue returns the value of a literal written by a variant (a
// number, maybe negative, a string, a bool), Unknown for other text.
func literalValue(text string) constant.Value {
	switch {
	case strings.HasPrefix(text, `"`):
		return constant.MakeFromLiteral(text, token.STRING, 0)
	case text == "true" || text == "false":
		return constant.MakeBool(text == "true")
	}
	kind := token.INT
	if strings.ContainsAny(text, ".e") {
		kind = token.FLOAT
	}
	x := constant.MakeFromLiteral(strings.TrimPrefix(text, "-"), kind, 0)
	if strings.HasPrefix(text, "-") {
		x = constant.UnaryOp(token.SUB, x, 0)
	}
	return x
}

// sameConst reports whether x and y are the same known value (numbers of
// either kind compared as numbers).
func sameConst(x, y constant.Value) bool {
	num := func(v constant.Value) bool { return v.Kind() == constant.Int || v.Kind() == constant.Float }
	if x.Kind() == constant.Unknown || x.Kind() != y.Kind() && (!num(x) || !num(y)) {
		return false
	}
	return constant.Compare(x, token.EQL, y)
}

// floatVariants are a float literal's value plus and minus one, written as
// float literals; none that rounds to the value itself, in float64 or, for a
// float32, in float32.
func floatVariants(tv types.TypeAndValue) []variant {
	f, _ := constant.Float64Val(tv.Value)
	b := underBasic(tv.Type)
	single := b != nil && b.Kind() == types.Float32
	var vs []variant
	for _, d := range []float64{1, -1} {
		if f+d == f || single && float32(f+d) == float32(f) {
			continue
		}
		v := strconv.FormatFloat(f+d, 'g', -1, 64)
		if !strings.ContainsAny(v, ".e") {
			v += ".0"
		}
		vs = append(vs, variant{mutator: "NumberLiteral", display: v, text: v})
	}
	return vs
}

// fits reports whether the integer v is a value of type t.
func fits(v constant.Value, t types.Type) bool {
	b := underBasic(t)
	if b == nil {
		return false
	}
	if b.Info()&types.IsUntyped != 0 {
		b, _ = types.Default(b).(*types.Basic)
	}
	switch {
	case b.Info()&(types.IsFloat|types.IsComplex) != 0:
		return true
	case b.Info()&types.IsInteger == 0:
		return false
	}
	bits := uint(64)
	switch b.Kind() {
	case types.Int8, types.Uint8:
		bits = 8
	case types.Int16, types.Uint16:
		bits = 16
	case types.Int32, types.Uint32:
		bits = 32
	}
	lo, hi := constant.MakeInt64(0), constant.Shift(constant.MakeInt64(1), token.SHL, bits)
	if b.Info()&types.IsUnsigned == 0 {
		hi = constant.Shift(constant.MakeInt64(1), token.SHL, bits-1)
		lo = constant.UnaryOp(token.SUB, hi, 0)
	}
	return constant.Compare(v, token.GEQ, lo) && constant.Compare(v, token.LSS, hi)
}

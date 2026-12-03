package instrument

import (
	"cmp"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
)

type multiUseObj struct {
	minOff int
	maxOff int
	offs   []int
}

// The replacements of the mutants whose replacement is code: what, written
// over the site's source (Mutant's Line:Col to EndLine:EndCol), is the
// mutant by hand, as a report's replacement is read (MTE). They keep the
// original's tokens where the mutant keeps them (the spaces in a literal, a
// comment), and its line breaks, so that what runs is on the line it is on in
// the source, and so is the code after it (the instrumented code keeps them:
// runtime.Caller, a panic's line); precedence, token boundaries, dynamic types,
// non-constant contexts, and sole uses of imports/locals are preserved so the
// single-range replacement compiles and matches the instrumented mutant. What
// a report shows (the variant's display) is apart.

// srcOf returns the file's source from p to q.
func (c *collector) srcOf(p, q token.Pos) string {
	return string(c.file.Src[c.fileOff(p):c.fileOff(q)])
}

// newlines returns the line breaks of s.
func newlines(s string) string { return strings.Repeat("\n", strings.Count(s, "\n")) }

// opChar reports whether b is a Go operator punctuation byte that can combine
// with an adjacent operator byte into a different token (e.g. --, ++, /*, //).
func opChar(b byte) bool {
	return strings.IndexByte("+-*/%&|^<>=!:", b) >= 0
}

// boolLit returns "true" or "false" when the predeclared boolean is not
// shadowed at pos, else "(0 == 0)" or "(0 != 0)".
func (c *collector) boolLit(pos token.Pos, val bool) string {
	name := "false"
	if val {
		name = "true"
	}
	if _, obj := c.scopeAt(pos).LookupParent(name, pos); obj != nil && obj.Parent() == types.Universe {
		return name
	}
	if val {
		return "(0 == 0)"
	}
	return "(0 != 0)"
}

// exprPrec returns the binding precedence of n (1..5 for binary operators,
// 6 for unary/deref, 7 for primary/atomic/parenthesized expressions).
func exprPrec(n ast.Node) int {
	switch x := n.(type) {
	case *ast.BinaryExpr:
		return x.Op.Precedence()
	case *ast.UnaryExpr, *ast.StarExpr:
		return token.UnaryPrec
	}
	return token.HighestPrec
}

// needsParens reports whether replacing node n with an expression of
// precedence prec inside parent p requires wrapping the replacement in
// parentheses to preserve AST grouping.
func needsParens(p, n ast.Node, prec int) bool {
	switch p := p.(type) {
	case *ast.IndexExpr:
		return p.X == n && prec < token.HighestPrec
	case *ast.IndexListExpr:
		return p.X == n && prec < token.HighestPrec
	case *ast.SliceExpr:
		return p.X == n && prec < token.HighestPrec
	case *ast.SelectorExpr:
		return p.X == n && prec < token.HighestPrec
	case *ast.TypeAssertExpr:
		return p.X == n && prec < token.HighestPrec
	case *ast.CallExpr:
		return p.Fun == n && prec < token.HighestPrec
	case *ast.UnaryExpr, *ast.StarExpr:
		return prec < token.UnaryPrec
	case *ast.BinaryExpr:
		return prec < p.Op.Precedence() || (p.Y == n && prec <= p.Op.Precedence())
	}
	return false
}

// swapRepl is x with its operator swapped for to: parenthesizing children when
// to binds tighter (or as tightly on the right: a|b<<c -> a&(b<<c)), spacing
// adjacent operator characters so tokens do not merge (a+-b -> a- -b,
// a**p -> a/ *p), and parenthesizing x when to binds less than x's operator
// inside a binary parent.
func (c *collector) swapRepl(x *ast.BinaryExpr, to token.Token) string {
	opEnd := x.OpPos + token.Pos(len(x.Op.String()))
	left := c.srcOf(x.Pos(), x.OpPos)
	if bx, ok := x.X.(*ast.BinaryExpr); ok && bx.Op.Precedence() < to.Precedence() {
		left = "(" + c.srcOf(x.X.Pos(), x.X.End()) + ")" + c.srcOf(x.X.End(), x.OpPos)
	}
	right := c.srcOf(opEnd, x.End())
	if by, ok := x.Y.(*ast.BinaryExpr); ok && by.Op.Precedence() <= to.Precedence() {
		right = c.srcOf(opEnd, x.Y.Pos()) + "(" + c.srcOf(x.Y.Pos(), x.Y.End()) + ")" + c.srcOf(x.Y.End(), x.End())
	}
	op := to.String()
	if len(left) > 0 && opChar(left[len(left)-1]) {
		op = " " + op
	}
	if len(right) > 0 && opChar(right[0]) {
		op = op + " "
	}
	out := left + op + right
	if p, ok := c.parent(0).(*ast.BinaryExpr); ok && (to.Precedence() < x.Op.Precedence() || (p.Y == x && to.Precedence() <= p.Op.Precedence())) {
		out = "(" + out + ")"
	}
	return out
}

// deadGuard wraps expr (which keeps kept from n) in an immediately-invoked
// function literal of type typ that keeps dropped imports/locals referenced
// inside an unreachable branch, preserving kept's line and the total line
// count of n.
func (c *collector) deadGuard(n, kept ast.Node, expr, typ string) string {
	dead := c.boolLit(n.Pos(), false)
	if kept == nil {
		return "func() " + typ + " { if " + dead + " { _ = " + code(c.src(n)) + " }; return " + expr + " }()"
	}
	before, after := c.srcOf(n.Pos(), kept.Pos()), c.srcOf(kept.End(), n.End())
	if !strings.Contains(before, "\n") && !strings.Contains(after, "\n") {
		return "func() " + typ + " { if " + dead + " { _ = " + code(c.src(n)) + " }; return " + expr + " }()"
	}
	return "func() " + typ + " { if " + dead + " { _ = " + code(c.src(n)) + " }; return (" + newlines(before) + expr + ")" + newlines(after) + " }()"
}

// aloneRepl is the left operand of x (a logical operation) alone, or the
// right one: its source, or where what is left out holds a line break, x
// with the other operand the value that leaves the kept one's (a && true,
// false || b, using (0 == 0)/(0 != 0) when shadowed), its line breaks after
// the operator. Preserves dynamic type when the kept operand is an untyped
// constant of a named boolean type, and guards dropped sole uses of locals or
// imports.
func (c *collector) aloneRepl(x *ast.BinaryExpr, right bool, tv types.TypeAndValue, typ string, canName bool) string {
	kept := x.X
	if right {
		kept = x.Y
	}
	k := c.srcOf(kept.Pos(), kept.End())
	if canName && c.dropsOnlyUse(x, kept) {
		return c.deadGuard(x, kept, k, typ)
	}
	unit := c.boolLit(x.Pos(), x.Op == token.LAND)
	opEnd := x.OpPos + token.Pos(len(x.Op.String()))
	var out string
	if right && strings.Contains(c.srcOf(x.Pos(), x.Y.Pos()), "\n") {
		out = unit + " " + x.Op.String() + newlines(c.srcOf(x.Pos(), x.OpPos)) + c.srcOf(opEnd, x.End())
	} else if !right && strings.Contains(c.srcOf(x.X.End(), x.End()), "\n") {
		out = c.srcOf(x.Pos(), opEnd) + newlines(c.srcOf(opEnd, x.End())) + unit
	}
	if out != "" {
		if canName && c.needsTypedExpr(x, kept, tv.Type) {
			return typ + "(" + out + ")"
		}
		return out
	}
	if canName && c.needsTypedExpr(x, kept, tv.Type) {
		return typ + "(" + k + ")"
	}
	if needsParens(c.parent(0), x, exprPrec(kept)) || c.touchesBoundaryOp(x, k) {
		return "(" + k + ")"
	}
	return k
}

// touchesBoundaryOp reports whether writing repl in place of n would abut an
// operator character immediately outside n and merge into a different token
// (e.g. a-^-b with ^-b -> -b becoming a--b).
func (c *collector) touchesBoundaryOp(n ast.Node, repl string) bool {
	if len(repl) == 0 {
		return false
	}
	off, end := c.fileOff(n.Pos()), c.fileOff(n.End())
	if off > 0 && opChar(c.file.Src[off-1]) && opChar(repl[0]) {
		return true
	}
	if end < len(c.file.Src) && opChar(c.file.Src[end]) && opChar(repl[len(repl)-1]) {
		return true
	}
	return false
}

// keptRepl is code that replaces n, from n's start to kept's start, and
// from kept's end to n's end (an operator, a call left out): kept's
// source (parenthesized if the surrounding context binds tighter or an
// adjacent operator character would merge tokens), where what is left out
// holds no line break. Otherwise, in parentheses, the line breaks before
// kept, and those after it in a slice of all of it (kept[:\n], kept a string
// or a []byte: a line break after kept would end the statement). Guards
// dropped sole uses of imports or local variables.
func (c *collector) keptRepl(n, kept ast.Node, typ string, canName bool) string {
	k := c.srcOf(kept.Pos(), kept.End())
	if canName && c.dropsOnlyUse(n, kept) {
		return c.deadGuard(n, kept, k, typ)
	}
	before, after := c.srcOf(n.Pos(), kept.Pos()), c.srcOf(kept.End(), n.End())
	switch {
	case !strings.Contains(after, "\n") && !strings.Contains(before, "\n"):
		if needsParens(c.parent(0), n, exprPrec(kept)) || c.touchesBoundaryOp(n, k) {
			return "(" + k + ")"
		}
		return k
	case !strings.Contains(after, "\n"):
		return "(" + newlines(before) + k + ")"
	}
	return "(" + newlines(before) + "(" + k + ")[:" + newlines(after) + "])"
}

// valueRepl is code that replaces e with value (a literal, a named constant,
// or a constant condition): preserves line breaks, avoids operator token
// merging, wraps constants that would fail compile-time constant checks
// (negative or out-of-bounds indices, zero divisors, make len>cap, negative
// shifts), preserves named/non-default dynamic types (Count(2)), and guards
// dropped sole uses of imports or locals.
func (c *collector) valueRepl(e ast.Expr, value string, t types.Type, typ string, canName bool) string {
	src := c.srcOf(e.Pos(), e.End())
	nl := newlines(src)
	if canName && c.dropsOnlyUse(e, nil) {
		val := value
		if nl != "" {
			val = "(" + nl + value + ")"
		}
		return c.deadGuard(e, nil, val, typ)
	}
	if canName && c.needsNonConst(e, value) {
		return "func() " + typ + " { return " + nl + value + " }()"
	}
	if c.needsTypedLiteral(e, value, t) {
		if canName {
			return typ + "(" + nl + value + ")"
		}
		if expr, ok := c.unimportedConstRepl(e, src, nl, value); ok {
			return expr
		}
	}
	if strings.Contains(src, "\n") || c.touchesBoundaryOp(e, value) {
		return "(" + nl + value + ")"
	}
	return value
}

// calleeRepl is call x with the name of the function it calls, name,
// swapped for to.
func (c *collector) calleeRepl(x *ast.CallExpr, name *ast.Ident, to string) string {
	return c.srcOf(x.Pos(), name.Pos()) + to + c.srcOf(name.End(), x.End())
}

// tokenRepl is statement s with its token at pos, tok, swapped for to (x +=
// y: x -= y, x = y; x++: x--).
func (c *collector) tokenRepl(s ast.Node, pos token.Pos, tok, to token.Token) string {
	return c.srcOf(s.Pos(), pos) + to.String() + c.srcOf(pos+token.Pos(len(tok.String())), s.End())
}

// emptyRepl is composite literal x without its elements, its type as
// written ([...]T as the array type it is, preserving any line breaks inside
// [...]), and the line breaks of its elements kept. Guards dropped sole uses
// of imports or local variables.
func (c *collector) emptyRepl(x *ast.CompositeLit, t types.Type, typeName string, canName bool) string {
	typ := c.srcOf(x.Type.Pos(), x.Type.End())
	if at, ok := x.Type.(*ast.ArrayType); ok {
		if _, ok := at.Len.(*ast.Ellipsis); ok {
			if a, ok := t.Underlying().(*types.Array); ok {
				typ = "[" + newlines(c.srcOf(at.Lbrack, at.Elt.Pos())) + strconv.FormatInt(a.Len(), 10) + "]" + c.srcOf(at.Elt.Pos(), at.Elt.End())
			}
		}
	}
	out := typ + "{" + newlines(c.srcOf(x.Lbrace, x.Rbrace)) + "}"
	if canName && c.dropsOnlyUse(x, nil) {
		return c.deadGuard(x, nil, out, typeName)
	}
	return out
}

// needsNonConst reports whether replacing e with constant literal value
// would be rejected by the Go compiler as an invalid compile-time constant
// (negative or out-of-bounds array/string index or slice bound, inverted
// slice bounds, constant zero divisor, make length > capacity, or negative
// shift count) whereas the instrumented switch evaluates it at runtime.
func (c *collector) needsNonConst(e ast.Expr, value string) bool {
	neg := strings.HasPrefix(value, "-")
	zero := value == "0" || value == "0.0" || value == "-0.0"
	iv, hasInt := strconv.ParseInt(value, 10, 64)
	var ch ast.Node = e
	for up := 0; ; up++ {
		p := c.parent(up)
		if _, ok := p.(*ast.ParenExpr); ok {
			ch = p
			continue
		}
		switch p := p.(type) {
		case *ast.IndexExpr:
			if p.Index != ch {
				return false
			}
			if neg {
				return true
			}
			if hasInt == nil {
				if n, ok := c.staticLen(p.X); ok && iv >= n {
					return true
				}
			}
		case *ast.SliceExpr:
			if p.Low != ch && p.High != ch && p.Max != ch {
				return false
			}
			if neg {
				return true
			}
			if hasInt == nil {
				if n, ok := c.staticLen(p.X); ok && iv > n {
					return true
				}
				lo, hasLo := c.constInt(p.Low)
				hi, hasHi := c.constInt(p.High)
				mx, hasMx := c.constInt(p.Max)
				switch ch {
				case p.Low:
					lo, hasLo = iv, true
				case p.High:
					hi, hasHi = iv, true
				case p.Max:
					mx, hasMx = iv, true
				}
				if (hasLo && hasHi && lo > hi) || (hasHi && hasMx && hi > mx) || (hasLo && hasMx && lo > mx) {
					return true
				}
			}
		case *ast.BinaryExpr:
			if p.Y != ch {
				return false
			}
			if neg && (p.Op == token.SHL || p.Op == token.SHR) {
				return true
			}
			if zero && (p.Op == token.QUO || p.Op == token.REM) {
				return true
			}
		case *ast.AssignStmt:
			if len(p.Rhs) == 1 && p.Rhs[0] == ch && zero && (p.Tok == token.QUO_ASSIGN || p.Tok == token.REM_ASSIGN) {
				return true
			}
		case *ast.CallExpr:
			id, _ := ast.Unparen(p.Fun).(*ast.Ident)
			if b, ok := c.info.Uses[id].(*types.Builtin); ok && b.Name() == "make" && len(p.Args) >= 2 {
				isLen := p.Args[1] == ch
				isCap := len(p.Args) == 3 && p.Args[2] == ch
				if !isLen && !isCap {
					return false
				}
				if neg {
					return true
				}
				if hasInt == nil && len(p.Args) == 3 {
					lv, hasL := c.constInt(p.Args[1])
					cv, hasC := c.constInt(p.Args[2])
					if isLen {
						lv, hasL = iv, true
					} else {
						cv, hasC = iv, true
					}
					if hasL && hasC && lv > cv {
						return true
					}
				}
			}
		}
		return false
	}
}

func (c *collector) staticLen(x ast.Expr) (int64, bool) {
	if tv, ok := c.info.Types[x]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
		return int64(len(constant.StringVal(tv.Value))), true
	}
	t := c.info.TypeOf(x)
	if t == nil {
		return 0, false
	}
	return typeStaticArrayLen(t)
}

// typeStaticArrayLen returns the compile-time array length bound for t,
// handling concrete arrays, pointers to arrays, and type-parameter constraints
// (e.g. func F[T ~[1]int](x T) where Go enforces constant bounds against any
// array term in the constraint's type set).
func typeStaticArrayLen(t types.Type) (int64, bool) {
	t = types.Unalias(t)
	if tp, ok := t.(*types.TypeParam); ok {
		return constraintArrayMinLen(tp.Constraint())
	}
	if ptr, ok := t.Underlying().(*types.Pointer); ok {
		t = ptr.Elem()
	}
	if a, ok := t.Underlying().(*types.Array); ok {
		return a.Len(), true
	}
	return 0, false
}

func constraintArrayMinLen(t types.Type) (int64, bool) {
	t = types.Unalias(t)
	switch u := t.Underlying().(type) {
	case *types.Array:
		return u.Len(), true
	case *types.Pointer:
		if a, ok := u.Elem().Underlying().(*types.Array); ok {
			return a.Len(), true
		}
	case *types.Union:
		var best int64
		found := false
		for i := range u.Len() {
			if n, ok := constraintArrayMinLen(u.Term(i).Type()); ok && (!found || n < best) {
				best, found = n, true
			}
		}
		return best, found
	case *types.Interface:
		var best int64
		found := false
		for i := range u.NumEmbeddeds() {
			if n, ok := constraintArrayMinLen(u.EmbeddedType(i)); ok && (!found || n < best) {
				best, found = n, true
			}
		}
		return best, found
	}
	return 0, false
}

// unimportedConstRepl expresses a mutated constant value using the original
// typed constant expression e when e's named type cannot be named in this file
// (e.g. decl.go defines `const N dep.Count = 3` and x.go returns `any(N)`
// without importing dep): `(N - 1)` / `(N + 1)` preserves the exact dynamic
// type dep.Count.
func (c *collector) unimportedConstRepl(e ast.Expr, src, nl, value string) (string, bool) {
	tv, ok := c.info.Types[e]
	if !ok || tv.Value == nil {
		return "", false
	}
	orig := tv.Value
	base := src
	if _, isIdent := ast.Unparen(e).(*ast.Ident); !isIdent {
		base = "(" + src + ")"
	}
	switch orig.Kind() {
	case constant.Bool:
		want := value == "true"
		if value != "true" && value != "false" {
			return "", false
		}
		if constant.BoolVal(orig) == want {
			return "(" + nl + base + ")", true
		}
		return "!(" + nl + base + ")", true
	case constant.Int, constant.Float:
		neg := strings.HasPrefix(value, "-")
		lit := strings.TrimPrefix(value, "-")
		tok := token.INT
		if strings.ContainsAny(lit, ".eEpP") {
			tok = token.FLOAT
		}
		target := constant.MakeFromLiteral(lit, tok, 0)
		if target.Kind() == constant.Unknown {
			return "", false
		}
		if neg {
			target = constant.UnaryOp(token.SUB, target, 0)
		}
		if constant.Sign(target) == 0 {
			return "(" + nl + base + " - " + base + ")", true
		}
		diff := constant.BinaryOp(target, token.SUB, orig)
		switch constant.Sign(diff) {
		case 0:
			return "(" + nl + base + ")", true
		case 1:
			return "(" + nl + base + " + " + diff.ExactString() + ")", true
		case -1:
			abs := constant.UnaryOp(token.SUB, diff, 0)
			return "(" + nl + base + " - " + abs.ExactString() + ")", true
		}
	}
	return "", false
}

func (c *collector) constInt(x ast.Expr) (int64, bool) {
	if x == nil {
		return 0, false
	}
	if tv, ok := c.info.Types[x]; ok && tv.Value != nil && tv.Value.Kind() == constant.Int {
		return constant.Int64Val(tv.Value)
	}
	return 0, false
}

// needsTypedLiteral reports whether replacing e (of type t) with untyped
// literal value would change its type because t is not the literal's default
// type and the surrounding context does not fix the type to t.
func (c *collector) needsTypedLiteral(e ast.Expr, value string, t types.Type) bool {
	if t == nil {
		return false
	}
	if b, ok := t.(*types.Basic); ok && b.Info()&types.IsUntyped != 0 {
		return false
	}
	def := defaultTypeOfLiteral(value)
	if types.Identical(t, def) {
		return false
	}
	return !c.contextFixesType(e, t)
}

// needsTypedExpr reports whether replacing binary expression x (of type t)
// with operand kept would lose type t (e.g. type Flag bool; x || false ->
// false where false is an untyped constant).
func (c *collector) needsTypedExpr(x *ast.BinaryExpr, kept ast.Expr, t types.Type) bool {
	if t == nil {
		return false
	}
	if b, ok := t.(*types.Basic); ok && b.Info()&types.IsUntyped != 0 {
		return false
	}
	if !c.isUntypedExpr(kept) {
		return false
	}
	if types.Identical(t, types.Typ[types.Bool]) {
		return false
	}
	return !c.contextFixesType(x, t)
}

// isUntypedExpr reports whether e produces an untyped value in Go when
// evaluated on its own (basic literal, untyped constant, comparison, unary
// over an untyped expr, or binary over two untyped exprs).
func (c *collector) isUntypedExpr(e ast.Expr) bool {
	switch e := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		if obj, ok := c.info.Uses[e].(*types.Const); ok {
			b, ok := obj.Type().(*types.Basic)
			return ok && b.Info()&types.IsUntyped != 0
		}
	case *ast.SelectorExpr:
		if obj, ok := c.info.Uses[e.Sel].(*types.Const); ok {
			b, ok := obj.Type().(*types.Basic)
			return ok && b.Info()&types.IsUntyped != 0
		}
	case *ast.UnaryExpr:
		return e.Op != token.AND && e.Op != token.ARROW && c.isUntypedExpr(e.X)
	case *ast.BinaryExpr:
		switch e.Op {
		case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
			return true // comparisons always produce untyped bool in Go
		}
		return c.isUntypedExpr(e.X) && c.isUntypedExpr(e.Y)
	}
	return false
}

func defaultTypeOfLiteral(value string) types.Type {
	switch {
	case value == "true" || value == "false" || value == "(0 == 0)" || value == "(0 != 0)":
		return types.Typ[types.Bool]
	case strings.HasPrefix(value, `"`):
		return types.Typ[types.String]
	case strings.ContainsAny(value, ".eE"):
		return types.Typ[types.Float64]
	default:
		return types.Typ[types.Int]
	}
}

// contextFixesType reports whether e's parent context forces e's type to want
// (so an untyped literal written in place of e gets type want without an
// explicit conversion).
func (c *collector) contextFixesType(e ast.Expr, want types.Type) bool {
	ch := e
	for up := 0; ; up++ {
		p := c.parent(up)
		if par, ok := p.(*ast.ParenExpr); ok {
			ch = par
			continue
		}
		switch p := p.(type) {
		case *ast.ReturnStmt:
			if sig := c.enclosingSig(); sig != nil {
				if idx := slices.Index(p.Results, ch); idx >= 0 && idx < sig.Results().Len() {
					return types.Identical(sig.Results().At(idx).Type(), want)
				}
			}
		case *ast.AssignStmt:
			if p.Tok == token.ASSIGN && len(p.Lhs) == len(p.Rhs) {
				if idx := slices.Index(p.Rhs, ch); idx >= 0 {
					if lt := c.info.TypeOf(p.Lhs[idx]); lt != nil {
						return types.Identical(lt, want)
					}
				}
			}
			if p.Tok != token.DEFINE && p.Tok != token.ASSIGN && len(p.Lhs) == 1 {
				if lt := c.info.TypeOf(p.Lhs[0]); lt != nil {
					return types.Identical(lt, want)
				}
			}
		case *ast.ValueSpec:
			if p.Type != nil {
				if vt := c.info.TypeOf(p.Type); vt != nil {
					return types.Identical(vt, want)
				}
			}
		case *ast.CallExpr:
			if c.info.Types[p.Fun].IsType() {
				// Non-interface conversion T(e) fixes e's type; interface
				// conversion like any(N) preserves N's dynamic concrete type.
				convT := c.info.TypeOf(p.Fun)
				return convT != nil && !types.IsInterface(convT)
			}
			// If any type argument of a generic call is inferred (no explicit
			// [...] or fewer explicit type args than TypeParams, e.g.
			// Pick[int](0, N)), replacing a typed arg with an untyped literal
			// can re-infer the default type instead of want.
			fun := ast.Unparen(p.Fun)
			explicit := 0
			switch idx := fun.(type) {
			case *ast.IndexExpr:
				fun = ast.Unparen(idx.X)
				explicit = 1
			case *ast.IndexListExpr:
				fun = ast.Unparen(idx.X)
				explicit = len(idx.Indices)
			}
			var fn *types.Func
			switch f := fun.(type) {
			case *ast.Ident:
				fn, _ = c.info.Uses[f].(*types.Func)
			case *ast.SelectorExpr:
				fn, _ = c.info.Uses[f.Sel].(*types.Func)
			}
			if fn != nil && fn.Signature().TypeParams().Len() > explicit {
				return false
			}
			if sig, ok := c.info.TypeOf(p.Fun).(*types.Signature); ok {
				if idx := slices.Index(p.Args, ch); idx >= 0 {
					params := sig.Params()
					if sig.Variadic() && idx >= params.Len()-1 {
						if sl, ok := params.At(params.Len() - 1).Type().(*types.Slice); ok {
							return types.Identical(sl.Elem(), want)
						}
					} else if idx < params.Len() {
						return types.Identical(params.At(idx).Type(), want)
					}
				}
			}
		case *ast.BinaryExpr:
			if p.Op != token.SHL && p.Op != token.SHR {
				other := p.X
				if other == ch {
					other = p.Y
				}
				if !c.isUntypedExpr(other) {
					if ot := c.info.TypeOf(other); ot != nil {
						return types.Identical(ot, want)
					}
				}
			}
		case *ast.IfStmt:
			return p.Cond == ch
		case *ast.ForStmt:
			return p.Cond == ch
		case *ast.CaseClause:
			if sw, ok := c.parent(up + 2).(*ast.SwitchStmt); ok {
				if sw.Tag == nil {
					return true
				}
				if tt := c.info.TypeOf(sw.Tag); tt != nil && !types.IsInterface(tt) {
					return types.Identical(tt, want)
				}
			}
		case *ast.IndexExpr:
			if p.Index == ch {
				if xt := c.info.TypeOf(p.X); xt != nil {
					if m, ok := xt.Underlying().(*types.Map); ok {
						return types.Identical(m.Key(), want)
					}
					return true
				}
			}
		case *ast.SliceExpr:
			return p.Low == ch || p.High == ch || p.Max == ch
		case *ast.CompositeLit:
			if ct := c.info.TypeOf(p); ct != nil {
				switch u := ct.Underlying().(type) {
				case *types.Slice:
					return types.Identical(u.Elem(), want)
				case *types.Array:
					return types.Identical(u.Elem(), want)
				case *types.Struct:
					if idx := slices.Index(p.Elts, ch); idx >= 0 && idx < u.NumFields() {
						return types.Identical(u.Field(idx).Type(), want)
					}
				}
			}
		case *ast.KeyValueExpr:
			if cl, ok := c.parent(up + 1).(*ast.CompositeLit); ok {
				if ct := c.info.TypeOf(cl); ct != nil {
					switch u := ct.Underlying().(type) {
					case *types.Map:
						if p.Key == ch {
							return types.Identical(u.Key(), want)
						}
						return types.Identical(u.Elem(), want)
					case *types.Slice:
						if p.Value == ch {
							return types.Identical(u.Elem(), want)
						}
					case *types.Array:
						if p.Value == ch {
							return types.Identical(u.Elem(), want)
						}
					case *types.Struct:
						if p.Value == ch {
							if id, ok := p.Key.(*ast.Ident); ok {
								if f := c.info.Uses[id]; f != nil {
									return types.Identical(f.Type(), want)
								}
							}
						}
					}
				}
			}
		}
		return false
	}
}

// initUseCounts lazily indexes all read uses of imported packages (including
// dot imports) and local variables (excluding parameters, receivers, named
// results, fields, package-level variables, and assignment/short-redeclaration
// LHS targets) across the file. Single-use objects are stored in sorted
// singleUses for O(log U) range checks; multi-use objects are stored per
// distinct object in multiUses (sorted by minOff) so deep repeated chains like
// `a && b && a && b ...` scan O(1) objects instead of O(operands).
func (c *collector) initUseCounts() {
	if c.usesReady {
		return
	}
	c.usesReady = true
	byObj := map[types.Object][]int{}
	dotPkgs := map[*types.Package]*types.PkgName{}
	for _, spec := range c.file.AST.Imports {
		if spec.Name != nil && spec.Name.Name == "." {
			if pn := c.info.PkgNameOf(spec); pn != nil {
				dotPkgs[pn.Imported()] = pn
			}
		}
	}
	params := map[types.Object]bool{}
	assignLHS := map[*ast.Ident]bool{}
	selIdents := map[*ast.Ident]bool{}
	markSig := func(sig *types.Signature) {
		if sig == nil {
			return
		}
		if r := sig.Recv(); r != nil {
			params[r] = true
		}
		for v := range sig.Params().Variables() {
			params[v] = true
		}
		for v := range sig.Results().Variables() {
			params[v] = true
		}
	}
	ast.Inspect(c.file.AST, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if fn, ok := c.info.Defs[n.Name].(*types.Func); ok {
				markSig(fn.Type().(*types.Signature))
			}
		case *ast.FuncLit:
			if sig, ok := c.info.TypeOf(n).(*types.Signature); ok {
				markSig(sig)
			}
		case *ast.AssignStmt:
			if n.Tok == token.ASSIGN || n.Tok == token.DEFINE {
				for _, lhs := range n.Lhs {
					if id, ok := ast.Unparen(lhs).(*ast.Ident); ok {
						assignLHS[id] = true
					}
				}
			}
		case *ast.RangeStmt:
			if n.Tok == token.ASSIGN || n.Tok == token.DEFINE {
				if id, ok := ast.Unparen(n.Key).(*ast.Ident); ok {
					assignLHS[id] = true
				}
				if id, ok := ast.Unparen(n.Value).(*ast.Ident); ok {
					assignLHS[id] = true
				}
			}
		case *ast.SelectorExpr:
			selIdents[n.Sel] = true
		}
		return true
	})
	pkgScope := c.pkg.Types.Scope()
	addUse := func(id *ast.Ident, obj types.Object) {
		byObj[obj] = append(byObj[obj], c.fileOff(id.Pos()))
	}
	ast.Inspect(c.file.AST, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		obj := c.info.Uses[id]
		if obj == nil {
			return true
		}
		switch o := obj.(type) {
		case *types.PkgName:
			addUse(id, o)
		case *types.Var:
			if !assignLHS[id] && o.Parent() != nil && o.Parent() != pkgScope && !o.IsField() && !params[o] {
				addUse(id, o)
			}
		}
		// Only package-scope symbols (Parent() == Pkg().Scope()) count as uses
		// of a dot-imported package; struct fields (q.Point{X: x}) and methods
		// have Parent() == nil and do not keep a dot import used.
		if len(dotPkgs) > 0 && !selIdents[id] && obj.Pkg() != nil && obj.Parent() == obj.Pkg().Scope() {
			if pn := dotPkgs[obj.Pkg()]; pn != nil {
				addUse(id, pn)
			}
		}
		return true
	})
	for _, offs := range byObj {
		slices.Sort(offs)
		if len(offs) == 1 {
			c.singleUses = append(c.singleUses, offs[0])
		} else if len(offs) > 1 {
			c.multiUses = append(c.multiUses, multiUseObj{
				minOff: offs[0],
				maxOff: offs[len(offs)-1],
				offs:   offs,
			})
		}
	}
	slices.Sort(c.singleUses)
	slices.SortFunc(c.multiUses, func(a, b multiUseObj) int { return cmp.Compare(a.minOff, b.minOff) })
}

// dropsOnlyUse reports whether replacing n with kept (or nothing when kept is
// nil) would drop all remaining uses in the file of some imported package or
// local variable, causing an unused import or unused variable compile error.
func (c *collector) dropsOnlyUse(n, kept ast.Node) bool {
	c.initUseCounts()
	if len(c.singleUses) == 0 && len(c.multiUses) == 0 {
		return false
	}
	nStart, nEnd := c.fileOff(n.Pos()), c.fileOff(n.End())
	kStart, kEnd := -1, -1
	if kept != nil {
		kStart, kEnd = c.fileOff(kept.Pos()), c.fileOff(kept.End())
	}
	// Check single-use objects in [nStart, nEnd) \ [kStart, kEnd) via O(log U)
	// binary searches on the at most two dropped sub-intervals.
	if len(c.singleUses) > 0 {
		leftEnd := nEnd
		if kStart >= 0 && kStart < leftEnd {
			leftEnd = kStart
		}
		if i, _ := slices.BinarySearch(c.singleUses, nStart); i < len(c.singleUses) && c.singleUses[i] < leftEnd {
			return true
		}
		if kEnd >= 0 && kEnd < nEnd {
			if i, _ := slices.BinarySearch(c.singleUses, kEnd); i < len(c.singleUses) && c.singleUses[i] < nEnd {
				return true
			}
		}
	}
	// Check multi-use objects whose entire [minOff, maxOff] span lies inside
	// [nStart, nEnd) and that have no occurrence inside [kStart, kEnd).
	if len(c.multiUses) > 0 {
		i, _ := slices.BinarySearchFunc(c.multiUses, nStart, func(m multiUseObj, target int) int {
			return cmp.Compare(m.minOff, target)
		})
		for ; i < len(c.multiUses) && c.multiUses[i].minOff < nEnd; i++ {
			m := c.multiUses[i]
			if m.maxOff >= nEnd {
				continue
			}
			if kStart < 0 {
				return true
			}
			if j, _ := slices.BinarySearch(m.offs, kStart); j >= len(m.offs) || m.offs[j] >= kEnd {
				return true
			}
		}
	}
	return false
}

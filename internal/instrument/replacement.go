package instrument

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

// The replacements of the mutants whose replacement is code: what, written
// over the site's source (Mutant's Line:Col to EndLine:EndCol), is the
// mutant by hand, as a report's replacement is read (MTE). They keep the
// original's tokens where the mutant keeps them (the spaces in a literal, a
// comment), and its line breaks, so that what runs is on the line it is on in
// the source, and so is the code after it (the instrumented code keeps them:
// runtime.Caller, a panic's line); an operator that binds less than the one
// it replaces is put in parentheses where the context needs them. What a
// report shows (the variant's display) is apart.

// srcOf returns the file's source from p to q.
func (c *collector) srcOf(p, q token.Pos) string {
	return string(c.file.Src[c.fileOff(p):c.fileOff(q)])
}

// newlines returns the line breaks of s.
func newlines(s string) string { return strings.Repeat("\n", strings.Count(s, "\n")) }

// swapRepl is x with its operator swapped for to: in parentheses when to
// binds less than x's operator and x is an operand of another binary
// operator (a && b && c: (a || b) && c, not a || b && c).
func (c *collector) swapRepl(x *ast.BinaryExpr, to token.Token) string {
	out := c.srcOf(x.Pos(), x.OpPos) + to.String() + c.srcOf(x.OpPos+token.Pos(len(x.Op.String())), x.End())
	if _, ok := c.parent(0).(*ast.BinaryExpr); ok && to.Precedence() < x.Op.Precedence() {
		out = "(" + out + ")"
	}
	return out
}

// aloneRepl is the left operand of x (a logical operation) alone, or the
// right one: its source, or where what is left out holds a line break, x
// with the other operand the value that leaves the kept one's (a && true,
// false || b), its line breaks after the operator.
func (c *collector) aloneRepl(x *ast.BinaryExpr, right bool) string {
	unit := "true"
	if x.Op == token.LOR {
		unit = "false"
	}
	opEnd := x.OpPos + token.Pos(len(x.Op.String()))
	if right {
		if !strings.Contains(c.srcOf(x.Pos(), x.Y.Pos()), "\n") {
			return c.srcOf(x.Y.Pos(), x.End())
		}
		return unit + " " + x.Op.String() + newlines(c.srcOf(x.Pos(), x.OpPos)) + c.srcOf(opEnd, x.End())
	}
	if !strings.Contains(c.srcOf(x.X.End(), x.End()), "\n") {
		return c.srcOf(x.Pos(), x.X.End())
	}
	return c.srcOf(x.Pos(), opEnd) + newlines(c.srcOf(opEnd, x.End())) + unit
}

// keptRepl is code that replaces n, from n's start to kept's start, and
// from kept's end to n's end (an operator, a call left out): kept's
// source, where what is left out holds no line break. Otherwise, in
// parentheses, the line breaks before kept, and those after it in a slice
// of all of it (kept[:\n], kept a string or a []byte: a line break after
// kept would end the statement).
func (c *collector) keptRepl(n, kept ast.Node) string {
	before, after := c.srcOf(n.Pos(), kept.Pos()), c.srcOf(kept.End(), n.End())
	k := c.srcOf(kept.Pos(), kept.End())
	switch {
	case !strings.Contains(after, "\n") && !strings.Contains(before, "\n"):
		return k
	case !strings.Contains(after, "\n"):
		return "(" + newlines(before) + k + ")"
	}
	return "(" + newlines(before) + "(" + k + ")[:" + newlines(after) + "])"
}

// valueRepl is code that replaces n with value (a literal, a constant
// condition): value, in parentheses with n's line breaks before it if n
// holds any, or if value is negative and n follows a minus (x-1: x-(-1),
// not x--1).
func (c *collector) valueRepl(n ast.Node, value string) string {
	src := c.srcOf(n.Pos(), n.End())
	off := c.fileOff(n.Pos())
	if strings.Contains(src, "\n") || strings.HasPrefix(value, "-") && off > 0 && c.file.Src[off-1] == '-' {
		return "(" + newlines(src) + value + ")"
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
// written ([...]T as the array type it is: [...]T{} has no element), the
// line breaks of its elements kept.
func (c *collector) emptyRepl(x *ast.CompositeLit, t types.Type) string {
	typ := c.srcOf(x.Type.Pos(), x.Type.End())
	if at, ok := x.Type.(*ast.ArrayType); ok {
		if _, ok := at.Len.(*ast.Ellipsis); ok {
			if a, ok := t.Underlying().(*types.Array); ok {
				typ = "[" + strconv.FormatInt(a.Len(), 10) + "]" + c.srcOf(at.Elt.Pos(), at.Elt.End())
			}
		}
	}
	return typ + "{" + newlines(c.srcOf(x.Lbrace, x.Rbrace)) + "}"
}

package instrument

import (
	"bytes"
	"fmt"
	"go/token"
	"strings"
)

type renderer struct {
	c           *collector
	src         []byte
	sites       []*site
	buf         bytes.Buffer
	p           string // prefix of generated identifiers
	file        string // per-file runtime handle
	rt          string // runtime package name
	ranges      []outRange
	usedAliases map[string]bool
}

func (r *renderer) w(format string, args ...any) { fmt.Fprintf(&r.buf, format, args...) }

// emit writes src[a:b], replacing the sites inside it (searched from index
// from in the pre-ordered site list) with their instrumented text.
func (r *renderer) emit(a, b, from int) {
	pos := a
	i := from
	for i < len(r.sites) {
		s := r.sites[i]
		if s.start >= b {
			break
		}
		if s.start < pos || s.end > b {
			i++
			continue
		}
		r.buf.Write(r.src[pos:s.start])
		begin := r.buf.Len()
		r.render(s, i)
		keys := make([]string, len(s.mutants))
		for k, m := range s.mutants {
			keys[k] = m.Key
		}
		r.ranges = append(r.ranges, outRange{start: begin, end: r.buf.Len(), keys: keys})
		for _, p := range s.needs {
			r.usedAliases[p] = true
		}
		pos = s.end
		i++
		if !s.insert {
			for i < len(r.sites) && r.sites[i].start < s.end {
				i++
			}
		}
	}
	r.buf.Write(r.src[pos:b])
}

// setup writes the declarations of operands from..to-1 of s into refs.
func (r *renderer) setup(s *site, i int, refs []string, from, to int) {
	for k := from; k < to; k++ {
		op := s.ops[k]
		switch {
		case op.inline:
			refs[k] = "(" + string(r.src[op.a:op.b]) + ")"
		case op.lazy != "":
			name := fmt.Sprintf("%sl%d", r.p, k)
			r.w("%s := func() %s { return ", name, op.lazy)
			r.emit(op.a, op.b, i+1)
			r.w(" }; ")
			refs[k] = name + "()"
		default:
			name := fmt.Sprintf("%s%d", r.p, k)
			if op.decl != "" {
				r.w("var %s %s = ", name, op.decl)
			} else {
				r.w("%s := ", name)
			}
			r.emit(op.a, op.b, i+1)
			r.w("; ")
			refs[k] = name
		}
	}
}

// pad writes the line breaks of the site's source that its instrumented text
// (written from begin) lost, so that the lines after it keep their numbers.
// It is called inside a block, where blank lines are harmless.
func (r *renderer) pad(s *site, begin int) {
	want := bytes.Count(r.src[s.start:s.end], []byte{'\n'})
	have := bytes.Count(r.buf.Bytes()[begin:], []byte{'\n'})
	for ; have < want; have++ {
		r.buf.WriteByte('\n')
	}
}

func (r *renderer) origExpr(s *site, refs []string) string {
	switch s.kind {
	case skBinary:
		return refs[0] + " " + s.op.String() + " " + refs[1]
	case skUnary:
		return s.op.String() + refs[0]
	case skCond:
		return refs[0]
	case skCall:
		return s.fun + "(" + joinArgs(refs, s.ellipsis) + ")"
	}
	panic("unreachable")
}

func (r *renderer) variantExpr(s *site, v variant, refs []string) string {
	switch {
	case v.drop:
		return refs[0]
	case v.fun != "":
		return v.fun + "(" + joinArgs(refs, s.ellipsis) + ")"
	}
	return refs[0] + " " + v.op.String() + " " + refs[1]
}

func joinArgs(refs []string, ellipsis bool) string {
	s := strings.Join(refs, ", ")
	if ellipsis {
		s += "..."
	}
	return s
}

func (r *renderer) earlyProbes(s *site) {
	for j, v := range s.vars {
		if !v.weak {
			continue
		}
		switch v.early {
		case "true":
			r.w("if !"+r.p+"o { %s.I(%d) }; ", r.file, s.first+j)
		case "false":
			r.w("if "+r.p+"o { %s.I(%d) }; ", r.file, s.first+j)
		}
	}
}

func (r *renderer) render(s *site, i int) {
	begin := r.buf.Len()
	n := len(s.vars)
	switch s.kind {
	case skBinary, skUnary, skCond, skCall:
		r.w("func() %s { "+r.p+"k := %s.V(%d, %d); ", s.typ, r.file, s.first, n)
		guarded := r.panicGuard(s)
		for j, v := range s.vars {
			if v.early != "" {
				r.w("if "+r.p+"k == %d { return %s }; ", j+1, v.early)
			}
		}
		refs := make([]string, len(s.ops))
		if s.kind == skCall && len(s.ops) > 0 {
			// A dropped call returns its first argument before the others
			// are evaluated.
			r.setup(s, i, refs, 0, 1)
			for j, v := range s.vars {
				if v.drop {
					r.w("if "+r.p+"k == %d { return %s }; ", j+1, refs[0])
				}
			}
			r.setup(s, i, refs, 1, len(s.ops))
		} else {
			r.setup(s, i, refs, 0, len(s.ops))
		}
		orig := r.origExpr(s, refs)
		r.w("if %s.Dry { var "+r.p+"o %s = %s; ", r.rt, s.typ, orig)
		r.earlyProbes(s)
		for j, v := range s.vars {
			if v.early != "" || !v.weak {
				continue
			}
			guard := ""
			if v.guard {
				guard = refs[1] + " == 0 || "
			}
			r.w("if %s(%s) != "+r.p+"o { %s.I(%d) }; ", guard, r.variantExpr(s, v, refs), r.file, s.first+j)
		}
		r.dryReturn(guarded)
		r.lateSwitch(s, refs)
		r.w("return %s", orig)
		r.pad(s, begin)
		r.w(" }()")
	case skLogical:
		r.w("func() %s { "+r.p+"k := %s.V(%d, %d); ", s.typ, r.file, s.first, n)
		guarded := r.panicGuard(s)
		for j, v := range s.vars {
			if v.early != "" {
				r.w("if "+r.p+"k == %d { return %s }; ", j+1, v.early)
			}
		}
		refs := make([]string, len(s.ops))
		r.setup(s, i, refs, 0, len(s.ops))
		// A variant is infected where the right operand, evaluated, decides
		// the result (inner: the swap, the left operand alone), or where it
		// is not evaluated (outer: the swap, the right operand alone, whose
		// value the original never looks at).
		inner, outer := "", ""
		for j, v := range s.vars {
			if v.early != "" || !v.weak {
				continue
			}
			probe := fmt.Sprintf("%s.I(%d); ", r.file, s.first+j)
			if !v.right {
				inner += probe
			}
			if !v.drop {
				outer += probe
			}
		}
		r.w("if %s.Dry { var "+r.p+"o %s = %s; ", r.rt, s.typ, refs[0])
		if s.op == token.LAND {
			r.w("if "+r.p+"o { "+r.p+"o = %s; ", refs[1])
			if inner != "" {
				r.w("if !"+r.p+"o { %s}; ", inner)
			}
			r.w("} else { %s}; ", outer)
		} else {
			r.w("if !"+r.p+"o { "+r.p+"o = %s; ", refs[1])
			if inner != "" {
				r.w("if "+r.p+"o { %s}; ", inner)
			}
			r.w("} else { %s}; ", outer)
		}
		r.earlyProbes(s)
		r.dryReturn(guarded)
		r.lateSwitch(s, refs)
		r.w("return %s %s %s", refs[0], s.op, refs[1])
		r.pad(s, begin)
		r.w(" }()")
	case skLiteral:
		r.w("func() %s { switch %s.V(%d, %d) { ", s.typ, r.file, s.first, n)
		for j, v := range s.vars {
			r.w("case %d: return %s; ", j+1, v.text)
		}
		r.w("}; return ")
		r.emit(s.start, s.end, i+1) // the sites in a composite literal
		r.w(" }()")
	case skBranch:
		r.w("if %s.V(%d, 1) == 1 { %s }; %s", r.file, s.first, s.op, s.orig)
	case skReturn:
		r.w("if %s.V(%d, 1) == 1 { return ", r.file, s.first)
		for _, op := range s.ops {
			r.emit(op.a, op.b, i+1)
			r.w(", ")
		}
		r.w("nil }; ")
		r.emit(s.start, s.end, i+1)
	case skRemove:
		r.w("if %s.V(%d, 1) == 0 { ", r.file, s.first)
		r.emit(s.start, s.end, i+1)
		r.pad(s, begin)
		r.w(" }")
	case skAssignOp:
		refs := make([]string, len(s.ops))
		r.w("{ ")
		r.setup(s, i, refs, 1, 2)
		r.w("switch %s.V(%d, %d) { ", r.file, s.first, n)
		for j, v := range s.vars {
			r.w("case %d: ", j+1)
			r.emit(s.ops[0].a, s.ops[0].b, i+1)
			r.w(" %s %s; ", v.op, refs[1])
		}
		r.w("default: ")
		r.emit(s.ops[0].a, s.ops[0].b, i+1)
		r.w(" %s %s", s.orig, refs[1])
		r.pad(s, begin)
		r.w(" } }")
	case skIncDec:
		r.w("switch %s.V(%d, 1) { case 1: ", r.file, s.first)
		r.emit(s.ops[0].a, s.ops[0].b, i+1)
		r.w("%s; default: ", s.op)
		r.emit(s.ops[0].a, s.ops[0].b, i+1)
		r.w("%s }", s.orig)
	case skEntry:
		r.w("%s.S(%d); ", r.file, s.probe)
		if s.twinCall != "" {
			r.w("if %s.Off(%d, %d) { %s }; ", r.file, s.lo, s.hi, s.twinCall)
		}
		if n == 0 {
			return
		}
		if n == 1 && s.vars[0].text == "return" {
			r.w("if %s.V(%d, 1) == 1 { return }; ", r.file, s.first)
			return
		}
		r.w("switch %s.V(%d, %d) { ", r.file, s.first, n)
		for j, v := range s.vars {
			r.w("case %d: %s; ", j+1, v.text)
		}
		r.w("}; ")
	}
}

// panicGuard makes the dry run count the site's weak variants as infected
// when it leaves the site by a panic: the original failed (an integer
// division by zero, a nil dereference in an operand) and a variant need not,
// or does not evaluate what failed. The dry run runs no mutant (k is 0);
// dryReturn sets k to -1 on the way out. Only sites that can panic get it:
// a closure with a defer is not inlined.
func (r *renderer) panicGuard(s *site) bool {
	if !s.mayPanic {
		return false
	}
	var marks strings.Builder
	for j, v := range s.vars {
		if v.weak {
			fmt.Fprintf(&marks, "%s.I(%d); ", r.file, s.first+j)
		}
	}
	if marks.Len() == 0 {
		return false
	}
	r.w("if %s.Dry { defer func() { if %sk == 0 { %s} }() }; ", r.rt, r.p, marks.String())
	return true
}

func (r *renderer) dryReturn(guarded bool) {
	if guarded {
		r.w("%sk = -1; ", r.p)
	}
	r.w("return %so }; ", r.p)
}

func (r *renderer) lateSwitch(s *site, refs []string) {
	late := false
	for _, v := range s.vars {
		if v.early == "" {
			late = true
		}
	}
	if !late {
		return
	}
	r.w("switch %sk { ", r.p)
	for j, v := range s.vars {
		if v.early != "" {
			continue
		}
		if s.kind == skLogical {
			switch {
			case v.drop:
				r.w("case %d: return %s; ", j+1, refs[0])
			case v.right:
				r.w("case %d: return %s; ", j+1, refs[1])
			default:
				r.w("case %d: return %s %s %s; ", j+1, refs[0], v.op, refs[1])
			}
			continue
		}
		r.w("case %d: return %s; ", j+1, r.variantExpr(s, v, refs))
	}
	r.w("}; ")
}

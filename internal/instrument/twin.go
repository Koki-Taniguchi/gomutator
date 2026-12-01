package instrument

import (
	"go/ast"
	"strconv"
	"strings"
)

// fastPaths gives every function with mutants an uninstrumented copy (its
// twin) and returns their declarations, to be appended to the file. The
// function's entry calls the twin unless the active mutant is one of its own,
// so that a mutant run executes instrumented code only in the function that
// holds the mutant. live are sorted by their start.
func (c *collector) fastPaths(live []*site) string {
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
		decl, call, ok := c.twin(s.fn, c.pfx+"T"+c.tag+"_"+strconv.Itoa(s.probe))
		if !ok {
			continue
		}
		s.lo, s.hi, s.twinCall = lo, hi, call
		out.WriteString(decl)
	}
	return out.String()
}

// twin returns the declaration of an uninstrumented copy of d named name and
// the statement that returns its result, or false when the copy would differ
// in a way a test can see: a type-parameterized function or receiver, a
// directive, an unnamed parameter, a direct recover (it only works in the
// deferred function itself) or runtime.Caller (the copy adds a frame).
func (c *collector) twin(d *ast.FuncDecl, name string) (decl, call string, ok bool) {
	if d.Type.TypeParams != nil || d.Recv == nil && (d.Name.Name == "init" || d.Name.Name == "main") {
		return "", "", false
	}
	if d.Doc != nil {
		for _, cm := range d.Doc.List {
			if strings.HasPrefix(cm.Text, "//go:") {
				return "", "", false
			}
		}
	}
	src := func(n ast.Node) string { return string(c.file.Src[c.fileOff(n.Pos()):c.fileOff(n.End())]) }
	body := src(d.Body)
	if strings.Contains(body, "recover(") || strings.Contains(body, "runtime.Call") {
		return "", "", false
	}
	if d.Recv != nil {
		t := d.Recv.List[0].Type
		if st, ok := t.(*ast.StarExpr); ok {
			t = st.X
		}
		switch ast.Unparen(t).(type) {
		case *ast.IndexExpr, *ast.IndexListExpr:
			return "", "", false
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
		return "", "", false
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
		return decl, call + "; return", true
	}
	return decl, "return " + call, true
}

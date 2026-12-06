package instrument

import (
	"bytes"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type siteKind int

const (
	skBinary siteKind = iota
	skLogical
	skUnary
	skCond
	skLiteral
	skCall
	skRemove
	skAssignOp
	skIncDec
	skEntry
	skBranch // break <-> continue
	skReturn // return ..., nil
)

const (
	condIf  = 1
	condFor = 2
)

type site struct {
	kind       siteKind
	start, end int
	insert     bool
	depth      int
	first      int
	pos        token.Pos
	typ        string   // result type of an expression site
	needs      []string // alias imports used by this site's type expressions
	ops        []*operand
	vars       []variant
	mutants    []*Mutant
	op         token.Token // binary, unary operator; replacement of assign and inc/dec
	orig       token.Token // original assign or inc/dec operator
	fun        string      // callee text of a call site
	probe      int         // entry: scope probe index
	// entry: the function, and the call of its uninstrumented copy taken
	// when no mutant in lo..hi-1 is active ("" for none); see fastPaths.
	fn       *ast.FuncDecl
	lo, hi   int
	twinCall string
	// mayPanic: the original can panic where a weak variant does not (an
	// integer division, or an operand a variant skips); see panicGuard.
	mayPanic bool
	// lines: what the site's operation does, the original's and the
	// variants', shows no line (no panic, no call into another package), so
	// that its operands are written on their own lines (setup).
	lines bool
}

type operand struct {
	expr   ast.Expr
	a, b   int
	pure   bool
	inline bool
	decl   string // explicit type of a hoisted operand ("" uses :=)
	lazy   string // logical operands: result type of the closure
}

type variant struct {
	mutator string
	display string
	early   string      // constant result returned before the operands are evaluated
	op      token.Token // replacement operator
	drop    bool        // the variant is the (first) operand itself
	right   bool        // the variant is the second operand itself (a logical site)
	fun     string      // replacement callee
	text    string      // literal replacement, or the returned values of an entry variant
	repl    string      // the replacement as code (replacement.go), where it is code
	weak    bool        // infection is decided in the dry run
	guard   bool        // integer division: infected when the divisor is zero
}

type collector struct {
	pkg    *Package
	framed map[types.Object]bool // functions whose frames a reader of the stack sees (framesSeen)
	sets   typeSets              // the package's (Package.sets)
	// lineDirs are the offsets of the file's line directives, once looked
	// for (holdsLineDirective).
	lineDirs []int
	info     *types.Info
	file     *SourceFile
	opts     *Options
	tf       *token.File
	tag      string
	pfx      string // prefix of every identifier the instrumenter declares
	arid     *aridMatcher
	gen      bool
	sites    []*site

	scopes []Scope
	decls  []ast.Node // the declaration of each scope
	probes int

	imports    map[string]string
	aliases    map[string]string
	aliasOrder []string

	ignored   map[int][]string // line -> the mutators it ignores (none: all)
	ignoredFn []ignoredFunc
	noSite    map[ast.Node]bool

	scopeName string
	scopeKey  string
	scopeOff  bool
	paths     map[ast.Node]string
	conds     map[ast.Expr]int
	parents   []ast.Node
	names     map[string]int

	feedsLog   map[ast.Stmt]bool   // statements of the current function that only feed logging
	skip       map[ast.Node]bool   // expressions not to mutate
	terminal   map[ast.Stmt]bool   // statements that must stay terminating (terminalStmts)
	fnSig      *types.Signature    // the function being walked, nil in a variable's initializer
	valued     map[*types.Var]bool // the package's variables declared with a value (packageVar)
	usesReady  bool
	singleUses []int
	multiUses  []multiUseObj
}

func newCollector(pkg *Package, f *SourceFile, opts *Options) *collector {
	if pkg.sets == nil {
		pkg.sets = typeSets{}
	}
	c := &collector{
		pkg: pkg, sets: pkg.sets, info: pkg.Info, file: f, opts: opts,
		tf:      pkg.Fset.File(f.AST.Pos()),
		tag:     FileTag(f.Rel),
		arid:    newAridMatcher(opts.AridCallees, !opts.MutateNoise),
		gen:     opts.ProbesOnly || ast.IsGenerated(f.AST),
		imports: map[string]string{},
		aliases: map[string]string{},
		ignored: map[int][]string{},
		noSite:  map[ast.Node]bool{},
		skip:    map[ast.Node]bool{},
		names:   map[string]int{},
	}
	for _, spec := range f.AST.Imports {
		pn := c.info.PkgNameOf(spec)
		if pn == nil || pn.Name() == "_" || pn.Name() == "." {
			continue
		}
		if _, ok := c.imports[pn.Imported().Path()]; !ok {
			c.imports[pn.Imported().Path()] = pn.Name()
		}
	}
	c.pfx = generatedPrefix(f.AST, slices.Concat(pkg.Types.Scope().Names(), pkg.Taken))
	c.readIgnores()
	return c
}

// generatedPrefix returns a prefix that no identifier of the file, and none
// of names (the package scope's, and those of the other files a build puts
// in the package's block), starts with: Prefix of them all.
func generatedPrefix(f *ast.File, names []string) string {
	names = slices.Clone(names)
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			names = append(names, id.Name)
		}
		return true
	})
	return Prefix(names)
}

// PrefixStem is what every name the instrumentation makes up starts with.
const PrefixStem = "_gm"

// Prefix returns a prefix that none of names starts with: "_gm", or
// "_gm1x", "_gm2x", ... on a clash. The names gomutator adds to a package
// (the runtime's import, the files' variables, the functions' copies, the
// imports of the files it adds) start with it.
func Prefix(names []string) string {
	for i := 0; ; i++ {
		p := PrefixStem
		if i > 0 {
			p += strconv.Itoa(i) + "x"
		}
		if !slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, p) }) {
			return p
		}
	}
}

func (c *collector) fileOff(p token.Pos) int { return c.tf.Offset(p) }

// line returns the line of p in the file, as Git counts lines: not the one
// a //line directive gives.
func (c *collector) line(p token.Pos) int { return c.tf.PositionFor(p, false).Line }

// Mutators are the names of the mutators.
var Mutators = []string{
	"ArithmeticOperator", "BitwiseOperator", "EqualityOperator", "LogicalOperator", "ConditionalExpression",
	"UnaryOperator", "BooleanLiteral", "StringLiteral", "MethodExpression", "AssignmentOperator",
	"UpdateOperator", "CallStatement", "FnValue", "AssignmentStatement", "BlockStatement", "LoopControl",
	"ErrorReturn", "NumberLiteral", "NamedConstant", "CompositeLiteral",
}

type ignoredFunc struct {
	fd       *ast.FuncDecl
	mutators []string // none: all
}

// ignoreDirective parses a "gomutator:ignore" comment. Mutator names after
// it limit it to those mutators; other words (a reason) are left alone.
func ignoreDirective(text string) ([]string, bool) {
	_, rest, ok := strings.Cut(text, "gomutator:ignore")
	if !ok {
		return nil, false
	}
	var ms []string
	for _, w := range strings.FieldsFunc(rest, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if slices.Contains(Mutators, w) {
			ms = append(ms, w)
		}
	}
	return ms, true
}

// readIgnores reads "gomutator:ignore" comments: a trailing comment ignores
// its line, a comment on its own line ignores the next one, and a function's
// doc comment ignores the function.
func (c *collector) readIgnores() {
	for _, d := range c.file.AST.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Doc == nil {
			continue
		}
		// Not Doc.Text(): it drops "//gomutator:ignore" as a directive.
		for _, cm := range fd.Doc.List {
			if ms, ok := ignoreDirective(cm.Text); ok {
				c.ignoredFn = append(c.ignoredFn, ignoredFunc{fd, ms})
				break
			}
		}
	}
	for _, g := range c.file.AST.Comments {
		for _, cm := range g.List {
			ms, ok := ignoreDirective(cm.Text)
			if !ok {
				continue
			}
			off := c.fileOff(cm.Pos())
			ls := off
			for ls > 0 && c.file.Src[ls-1] != '\n' {
				ls--
			}
			l := c.line(cm.Pos())
			if strings.TrimSpace(string(c.file.Src[ls:off])) != "" {
				c.ignored[l] = ms
			} else {
				c.ignored[l+1] = ms
			}
		}
	}
}

// isIgnored reports whether n is ignored for every mutator.
func (c *collector) isIgnored(n ast.Node) bool {
	return c.ignores(n, "")
}

// ignores reports whether n is ignored for mutator m ("": for every one).
func (c *collector) ignores(n ast.Node, m string) bool {
	covers := func(ms []string) bool { return len(ms) == 0 || m != "" && slices.Contains(ms, m) }
	if ms, ok := c.ignored[c.line(n.Pos())]; ok && covers(ms) {
		return true
	}
	for _, f := range c.ignoredFn {
		if f.fd.Pos() <= n.Pos() && n.End() <= f.fd.End() && covers(f.mutators) {
			return true
		}
	}
	return false
}

func (c *collector) collect() {
	for _, decl := range c.file.AST.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			c.enterScope(c.uniqueName(funcName(d)), d, true)
			if fn, ok := c.info.Defs[d.Name].(*types.Func); ok && c.arid.match(fn) {
				c.scopeOff = true // a logging function (--arid-callee) is not mutated either
			}
			c.scopeOff = c.scopeOff || c.testsChange(d)
			entry := &site{kind: skEntry, start: c.fileOff(d.Body.Lbrace) + 1, insert: true, probe: c.probes - 1, pos: d.Pos(), fn: d}
			entry.end = entry.start
			if !c.gen && !c.scopeOff {
				c.feedsLog = c.logOnly(d.Body)
				c.terminal = terminalStmts(d)
				c.fnSig = nil
				if fn, ok := c.info.Defs[d.Name].(*types.Func); ok {
					c.fnSig = fn.Signature()
				}
				c.walk(d.Body)
				c.fnValue(d, entry)
				c.feedsLog = nil
			}
			c.sites = append(c.sites, entry)
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				vs := spec.(*ast.ValueSpec)
				if len(vs.Values) == 0 {
					continue
				}
				c.enterScope(c.uniqueName("var:"+vs.Names[0].Name), vs, false)
				c.scopeOff = c.scopeOff || c.testsChange(vs)
				if !c.gen && !c.scopeOff {
					c.terminal, c.fnSig = terminalStmts(vs), nil
					for _, v := range vs.Values {
						c.walk(v)
					}
				}
			}
		}
	}
	c.finalize()
}

// testsChange reports whether the declaration n is another thing where the
// package is built with its test files: its code uses a name of the
// universe that they declare (Package.Hidden), or what it means differs
// there (Package.Differs).
func (c *collector) testsChange(n ast.Node) bool {
	return c.pkg.UsesHidden(n) || c.pkg.Differs[n]
}

func (c *collector) uniqueName(name string) string {
	c.names[name]++
	if n := c.names[name]; n > 1 {
		return name + "#" + strconv.Itoa(n)
	}
	return name
}

func funcName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	t := d.Recv.List[0].Type
	star := false
	if s, ok := t.(*ast.StarExpr); ok {
		star, t = true, s.X
	}
	switch x := t.(type) {
	case *ast.IndexExpr:
		t = x.X
	case *ast.IndexListExpr:
		t = x.X
	}
	name := "?"
	if id, ok := t.(*ast.Ident); ok {
		name = id.Name
	}
	if star {
		return "(*" + name + ")." + d.Name.Name
	}
	return name + "." + d.Name.Name
}

func (c *collector) enterScope(name string, node ast.Node, probe bool) {
	c.scopeName = name
	c.scopeKey = c.file.Rel + "#" + name
	c.scopeOff = c.isIgnored(node)
	sc := Scope{
		Key: c.scopeKey, Name: name,
		Hash:  tokenHash(c.file.Src[c.fileOff(node.Pos()):c.fileOff(node.End())]),
		Probe: -1,
		Line:  c.line(node.Pos()), EndLine: c.line(node.End()),
	}
	if probe {
		sc.Probe = c.probes
		c.probes++
	}
	c.scopes = append(c.scopes, sc)
	c.decls = append(c.decls, node)
	c.paths = map[ast.Node]string{}
	c.conds = map[ast.Expr]int{}
	var stack []int
	var path []string
	ast.Inspect(node, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			path = path[:len(path)-1]
			return true
		}
		idx := 0
		if len(stack) > 0 {
			idx = stack[len(stack)-1]
			stack[len(stack)-1]++
		}
		path = append(path, strconv.Itoa(idx))
		c.paths[n] = strings.Join(path, ".")
		stack = append(stack, 0)
		return true
	})
}

func (c *collector) walk(root ast.Node) {
	c.parents = c.parents[:0]
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			c.parents = c.parents[:len(c.parents)-1]
			return true
		}
		if !c.visit(n) {
			return false
		}
		c.parents = append(c.parents, n)
		return true
	})
}

func (c *collector) parent(up int) ast.Node {
	if i := len(c.parents) - 1 - up; i >= 0 {
		return c.parents[i]
	}
	return nil
}

func (c *collector) visit(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.GenDecl:
		return n.Tok == token.VAR
	case *ast.TypeSpec:
		return false
	case ast.Stmt:
		if c.aridStmt(n) {
			return false
		}
		if s, ok := n.(*ast.IfStmt); ok && c.logsAfterInit(s) {
			c.skip[s.Cond] = true
			return true
		}
		c.stmt(n)
		return true
	case ast.Expr:
		if c.skip[n] {
			return false
		}
		tv, ok := c.info.Types[n]
		if !ok {
			return true
		}
		if tv.IsType() {
			return false
		}
		if tv.Value != nil {
			c.literal(n, tv)
			return false
		}
		if tv.IsValue() {
			c.expr(n, tv)
		}
		return true
	}
	return true
}

func (c *collector) inList() bool {
	switch c.parent(0).(type) {
	case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause, *ast.LabeledStmt:
		return true
	}
	return false
}

func (c *collector) stmt(s ast.Stmt) {
	switch s := s.(type) {
	case *ast.IfStmt:
		c.conds[ast.Unparen(s.Cond)] = condIf
		// The if's own body: its condition set to false does the same.
		if b, ok := s.Else.(*ast.BlockStmt); ok {
			c.blockRemoval(b.List, b, s, "{}")
		}
	case *ast.RangeStmt:
		c.blockRemoval(s.Body.List, s.Body, s, "{}")
	case *ast.CaseClause: // in the body of a switch statement
		c.blockRemoval(s.Body, s, c.parent(1).(ast.Stmt), c.clauseHeader(s.Colon, s))
	case *ast.CommClause: // in the body of a select statement
		c.blockRemoval(s.Body, s, c.parent(1).(ast.Stmt), c.clauseHeader(s.Colon, s))
	case *ast.BranchStmt:
		c.loopControl(s)
	case *ast.ReturnStmt:
		c.errorReturn(s)
	case *ast.ForStmt:
		c.conds[ast.Unparen(s.Cond)] = condFor // nil, without a condition: no expression's
	case *ast.DeferStmt:
		// The deferred call's function and arguments are evaluated where the
		// statement runs; wrapping the call would defer their evaluation.
		c.noSite[s.Call] = true
	case *ast.GoStmt:
		c.noSite[s.Call] = true
	case *ast.ExprStmt:
		call, ok := ast.Unparen(s.X).(*ast.CallExpr)
		if !ok || !c.inList() || !c.removable(call) {
			return
		}
		st := c.newSite(skRemove, s)
		c.addVariants(st, s, nil, variant{mutator: "CallStatement", display: "(removed)"})
	case *ast.AssignStmt:
		if s.Tok == token.ASSIGN {
			c.assignmentRemoval(s)
			return
		}
		// x op= y (one on each side), not := nor a for's post statement.
		to, ok := assignOps[s.Tok]
		if !ok || !c.inList() {
			return
		}
		// The left side is written twice; the right side is evaluated once,
		// before it, which keeps the order only when the left side has no
		// side effects.
		lt := c.info.TypeOf(s.Lhs[0])
		if !c.sideEffectFree(s.Lhs[0]) || c.multiline(s.Lhs[0]) {
			return
		}
		var vs []variant
		add := func(op token.Token) {
			vs = append(vs, variant{mutator: "AssignmentOperator", display: c.text(s.Lhs[0]) + " " + op.String() + " " + c.text(s.Rhs[0]), repl: c.tokenRepl(s, s.TokPos, s.Tok, op), op: op})
		}
		switch {
		case to == token.QUO_ASSIGN && isZero(c.info.Types[s.Rhs[0]]):
		case s.Tok == token.ADD_ASSIGN || s.Tok == token.SUB_ASSIGN || s.Tok == token.MUL_ASSIGN || s.Tok == token.QUO_ASSIGN:
			if c.sets.isNumeric(lt) {
				add(to)
			}
		case c.sets.isInteger(lt):
			add(to)
		}
		// The right side alone (x += y → x = y), but for a shift, whose
		// count is of another type, and where it is the same: x &= 0 and
		// x *= 0 of integers, x += y right after var x int (or string).
		same := c.sets.isInteger(lt) && (s.Tok == token.AND_ASSIGN || s.Tok == token.MUL_ASSIGN) && isZero(c.info.Types[s.Rhs[0]]) ||
			(c.sets.isInteger(lt) || c.sets.allBasic(lt, types.IsString)) && (s.Tok == token.ADD_ASSIGN || s.Tok == token.OR_ASSIGN || s.Tok == token.XOR_ASSIGN) && c.zeroBefore(s)
		if s.Tok != token.SHL_ASSIGN && s.Tok != token.SHR_ASSIGN && !same {
			add(token.ASSIGN)
		}
		st := c.newSite(skAssignOp, s) // registered with a variant at least (addVariants)
		st.orig = s.Tok
		st.ops = []*operand{c.operand(s.Lhs[0]), c.operand(s.Rhs[0])}
		// The left side is written after the right one.
		rhs := c.info.TypeOf(s.Rhs[0])
		st.lines = c.panicFree(s.Lhs[0]) && c.opPanicFree(s.Tok-token.ADD_ASSIGN+token.ADD, lt, lt, rhs)
		for _, v := range vs {
			st.lines = st.lines && (v.op == token.ASSIGN || c.opPanicFree(v.op-token.ADD_ASSIGN+token.ADD, lt, lt, rhs))
		}
		c.addVariants(st, s, nil, vs...)
	case *ast.IncDecStmt:
		if !c.inList() || c.multiline(s.X) {
			return
		}
		to := token.DEC
		if s.Tok == token.DEC {
			to = token.INC
		}
		st := c.newSite(skIncDec, s)
		st.op, st.orig = to, s.Tok
		st.ops = []*operand{c.operand(s.X)}
		c.addVariants(st, s, nil, variant{mutator: "UpdateOperator", display: c.text(s.X) + to.String(), repl: c.tokenRepl(s, s.TokPos, s.Tok, to)})
	}
}

func (c *collector) newSite(kind siteKind, n ast.Node) *site {
	return &site{kind: kind, start: c.fileOff(n.Pos()), end: c.fileOff(n.End()), depth: len(c.parents), pos: n.Pos()}
}

func (c *collector) operand(e ast.Expr) *operand {
	return &operand{expr: e, a: c.fileOff(e.Pos()), b: c.fileOff(e.End()), pure: c.pure(e)}
}

// addVariants turns variants into mutants and registers the site, with
// the alias imports its type expressions use (needs).
func (c *collector) addVariants(s *site, n ast.Node, needs []string, vs ...variant) {
	if len(vs) == 0 {
		return
	}
	var kept []variant
	for _, v := range vs {
		if !c.opts.ExcludeMutators[v.mutator] && !c.ignores(n, v.mutator) {
			kept = append(kept, v)
		}
	}
	if len(kept) == 0 || c.holdsLineDirective(s.start, s.end) {
		return
	}
	s.vars = kept
	s.needs = append(s.needs, needs...)
	// The file's own lines, as Git counts them, not a //line directive's.
	start, end := c.tf.PositionFor(n.Pos(), false), c.tf.PositionFor(n.End(), false)
	path := c.paths[n]
	orig := c.text(n)
	if s.kind == skEntry {
		orig = "func " + c.scopeName
	}
	// The original's tokens: a mutant accepted as equivalent is not the
	// same mutant once the code it replaces changed.
	origHash := tokenHash(c.src(n))
	// What is shown collapses white space, in literals too: the left and the
	// right operand alone of (s == "a  b") && (s == "a b") show alike, and
	// so do two calls written alike (at() && at()). Those get their role in
	// the key and the text, under a part ("alike") no earlier key had: the
	// key they shared, and the numbered ones of earlier versions ("1", "2"),
	// name neither (an accepted one is told gone, not moved to the other).
	// Keys are then unique: a node has one site, and its path is its own.
	alike := map[string]int{}
	for _, v := range kept {
		alike[v.mutator+"\x00"+v.display]++
	}
	nth := map[string]int{}
	for _, v := range kept {
		key := hashKey(c.file.Rel, c.scopeName, path, v.mutator, origHash, v.display)
		roleShown := ""
		if k := v.mutator + "\x00" + v.display; alike[k] > 1 {
			nth[k]++
			role := strconv.Itoa(nth[k])
			switch {
			case v.drop && s.kind == skLogical:
				role = "left"
			case v.right:
				role = "right"
			}
			key = hashKey(c.file.Rel, c.scopeName, path, v.mutator, origHash, v.display, "alike", role)
			if role == "left" || role == "right" {
				roleShown = role + " operand"
			}
		}
		shown, repl := cut(v.display), v.repl
		if repl == "" {
			repl = shown // not code ("(removed)"), or the same
		}
		if shown == repl {
			shown = ""
		}
		m := &Mutant{
			Key:  key,
			File: c.file.Rel, Scope: c.scopeKey, Func: c.scopeName,
			Mutator: v.mutator, Original: cut(orig), Replacement: repl, Display: shown, Role: roleShown,
			Line: start.Line, Col: start.Column, EndLine: end.Line, EndCol: end.Column,
			Weak: v.weak,
		}
		s.mutants = append(s.mutants, m)
	}
	if s.kind != skEntry {
		c.sites = append(c.sites, s)
	}
}

// holdsLineDirective reports whether the file's src[start:end] holds a line
// directive (/*line f:L*/, //line f:L): a site there is left as it is. Its
// code is written anew, without the comments between its operands, and the
// directive would go, and with it what it says of every position after it
// (a panic's line, the right operand alone's, the next function's).
func (c *collector) holdsLineDirective(start, end int) bool {
	if c.lineDirs == nil {
		c.lineDirs = []int{} // none: looked for
		for _, g := range c.file.AST.Comments {
			for _, cm := range g.List {
				if off := c.fileOff(cm.Pos()); lineDirective(c.file.Src, off) {
					c.lineDirs = append(c.lineDirs, off)
				}
			}
		}
	}
	i, _ := slices.BinarySearch(c.lineDirs, start) // in the source's order
	return i < len(c.lineDirs) && c.lineDirs[i] < end
}

// lineDirective reports whether the raw comment starting at src[off:] is a
// line directive as Go's compiler reads it (cmd/compile/internal/syntax's
// scanner.go and parser.go updateBase): raw bytes must begin with "//line "
// at column 1 or "/*line " anywhere (never "/*li\rne ...*/"), scanning raw
// src rather than ast.Comment.End() (which drops CRs), and allowing CR/LF
// inside the filename before the final :line or :line:col.
func lineDirective(src []byte, off int) bool {
	if off < 0 || off >= len(src) {
		return false
	}
	s := src[off:]
	var rest []byte
	switch {
	case bytes.HasPrefix(s, []byte("//line ")):
		if off > 0 && src[off-1] != '\n' {
			return false
		}
		if nl := bytes.IndexByte(s, '\n'); nl >= 0 {
			s = s[:nl]
		}
		rest = bytes.TrimSuffix(s[len("//line "):], []byte("\r"))
	case bytes.HasPrefix(s, []byte("/*line ")):
		idx := bytes.Index(s[2:], []byte("*/"))
		if idx < 0 {
			return false
		}
		rest = s[len("/*line ") : 2+idx]
	default:
		return false
	}
	colon := bytes.LastIndexByte(rest, ':')
	if colon < 0 {
		return false
	}
	digits := rest[colon+1:]
	if len(digits) == 0 {
		return false
	}
	for _, b := range digits {
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}

// text returns n's source with runs of white space collapsed.
func (c *collector) text(n ast.Node) string {
	return strings.Join(strings.Fields(string(c.src(n))), " ")
}

// cut shortens a text over 120 bytes for the report, at a character (source
// is UTF-8: within 3 bytes). Keys and code use the whole text: two long
// operands that start alike are different mutants.
func cut(s string) string {
	if len(s) <= 120 {
		return s
	}
	k := 117
	for !utf8.RuneStart(s[k]) {
		k--
	}
	return s[:k] + "..."
}

// src returns n's source.
func (c *collector) src(n ast.Node) []byte {
	return c.file.Src[c.fileOff(n.Pos()):c.fileOff(n.End())]
}

// pure reports whether e can be evaluated more than once without side effects.
func (c *collector) pure(e ast.Expr) bool {
	e = ast.Unparen(e)
	if c.info.Types[e].Value != nil { // a constant
		return true
	}
	switch e := e.(type) {
	case *ast.Ident, *ast.BasicLit:
		return true
	case *ast.SelectorExpr:
		if sel := c.info.Selections[e]; sel != nil {
			return sel.Kind() == types.FieldVal && c.pure(e.X)
		}
		_, ok := c.info.Uses[e.Sel].(*types.Var)
		return ok
	case *ast.StarExpr:
		return c.pure(e.X)
	}
	return false
}

func underBasic(t types.Type) *types.Basic {
	if t == nil {
		return nil
	}
	b, _ := t.Underlying().(*types.Basic)
	return b
}

// observable reports whether == on values of type t tells apart whatever a
// test can: the dry run decides infection with !=. Floats are not (-0.0 ==
// 0.0, while 1/x and fmt tell them apart), nor are types without ==.
func (m typeSets) observable(t types.Type) bool {
	return m.allBasic(t, types.IsInteger|types.IsString|types.IsBoolean)
}

func (m typeSets) isNumeric(t types.Type) bool { return m.allBasic(t, types.IsNumeric) }

func (m typeSets) isInteger(t types.Type) bool { return m.allBasic(t, types.IsInteger) }

// typeSets memoizes typeSetOf for one package (Package.sets): every operator
// on a type parameter asks for its constraint's type set again, and a
// constraint is met again through others.
type typeSets map[*types.Interface]typeSet

// allBasic reports whether every type t can be is a basic type with one of
// the info bits: t's underlying type, or every term of a type parameter's
// type set (an operator valid for all of them is valid in generic code).
func (m typeSets) allBasic(t types.Type, info types.BasicInfo) bool {
	bs, ok := m.basicsOf(t)
	for k, b := range types.Typ {
		if bs&(1<<k) != 0 {
			ok = ok && b.Info()&info != 0
		}
	}
	return ok
}

// kinds is a set of basic types, by kind.
type kinds uint64

// basicsOf returns the basic types t can be: its underlying type, or those
// of the terms of a type parameter's type set; false when one is not basic,
// or the set lists no types (any, a method set) or is empty.
func (m typeSets) basicsOf(t types.Type) (kinds, bool) {
	t = types.Unalias(t) // type U = T
	if tp, ok := t.(*types.TypeParam); ok {
		iface, ok := tp.Constraint().Underlying().(*types.Interface)
		if !ok {
			return 0, false
		}
		s := typeSetOf(iface, m)
		var bs kinds
		for _, tm := range s.terms {
			b := underBasic(tm.typ)
			if b == nil {
				return 0, false
			}
			bs |= 1 << b.Kind()
		}
		return bs, !s.all && bs != 0
	}
	if b := underBasic(t); b != nil {
		return 1 << b.Kind(), true
	}
	return 0, false
}

// typeSet is what typeSetOf finds of an interface's type set: all types (no
// element restricts it: a method set, a union with any as a term), all
// comparable ones (comparable, with all), or those its terms list.
type typeSet struct {
	all, comparable bool
	terms           []term
}

// term is a term of a type set: the type, or (tilde) every type whose
// underlying type it is.
type term struct {
	tilde bool
	typ   types.Type
}

// meet returns the intersection of terms x and y, if any: ~int and ~int is
// ~int, ~string and A (type A string) is A, A and B are none.
func meet(x, y term) (term, bool) {
	switch {
	case x.tilde && y.tilde, !x.tilde && !y.tilde:
		return x, types.Identical(x.typ, y.typ)
	case x.tilde:
		return y, types.Identical(x.typ, y.typ.Underlying())
	default:
		return x, types.Identical(x.typ.Underlying(), y.typ)
	}
}

// addTerm adds t to ts unless it is there.
func addTerm(ts []term, t term) []term {
	for _, u := range ts {
		if u.tilde == t.tilde && types.Identical(u.typ, t.typ) {
			return ts
		}
	}
	return append(ts, t)
}

// typeSetOf returns iface's type set, the intersection of its embedded
// elements' (interface{ ~int | ~string; ~int } is ~int, interface{ A | ~int;
// B | ~int } is ~int for type A string, type B string). With comparable, it
// keeps the strictly comparable terms (interface{ comparable; ~int | ~[]byte }
// is ~int), as go/types' intersectTermLists. memo holds the interfaces
// walked: a constraint can be met again through others, as many times as
// there are paths to it.
func typeSetOf(iface *types.Interface, memo map[*types.Interface]typeSet) typeSet {
	if s, ok := memo[iface]; ok {
		return s
	}
	s := typeSet{all: true}
	for e := range iface.EmbeddedTypes() {
		var es typeSet
		add := func(t types.Type, tilde bool) {
			if u, ok := t.Underlying().(*types.Interface); ok { // a constraint as a term (Floats | ~int): its types
				ts := typeSetOf(u, memo)
				es.all = es.all || ts.all // with any, any type
				for _, tm := range ts.terms {
					es.terms = addTerm(es.terms, tm)
				}
				return
			}
			es.terms = addTerm(es.terms, term{tilde, t})
		}
		switch u := e.(type) {
		case *types.Union:
			for t := range u.Terms() {
				add(t.Type(), t.Tilde())
			}
		default:
			if types.Unalias(e) == types.Universe.Lookup("comparable").Type() {
				es = typeSet{all: true, comparable: true}
			} else if u, ok := e.Underlying().(*types.Interface); ok {
				es = typeSetOf(u, memo) // an embedded constraint, with comparable if it has it
			} else {
				add(e, false)
			}
		}
		switch {
		case es.all:
			if es.comparable && s.all {
				s.comparable = true
			} else if es.comparable {
				s.terms = strictlyComparable(s.terms)
			}
		case s.all:
			s.all, s.terms = false, es.terms
			if s.comparable {
				s.comparable, s.terms = false, strictlyComparable(s.terms)
			}
		default:
			var both []term
			for _, x := range s.terms {
				for _, y := range es.terms {
					if t, ok := meet(x, y); ok {
						both = addTerm(both, t)
					}
				}
			}
			s.terms = both
		}
	}
	memo[iface] = s
	return s
}

// strictlyComparable returns the terms whose types are strictly comparable
// (go/types' comparableType, not dynamic): not a slice, map or function, nor
// an interface (a field's or an element's), nor a struct or array holding
// one; a type parameter is when its type set is (E comparable: [1]E is).
func strictlyComparable(ts []term) []term {
	var out []term
	for _, t := range ts {
		if strict(t.typ) {
			out = append(out, t)
		}
	}
	return out
}

func strict(t types.Type) bool {
	return strictSeen(t, map[types.Type]bool{})
}

// strictSeen is strict, walking each type once (seen), as comparableType
// does: a type met again (held twice, a cycle) is decided already, or
// being decided, and a false answer ends the walk at once.
func strictSeen(t types.Type, seen map[types.Type]bool) bool {
	if seen[t] {
		return true
	}
	seen[t] = true
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Kind() != types.UntypedNil
	case *types.Pointer, *types.Chan:
		return true
	case *types.Struct:
		for f := range u.Fields() {
			if !strictSeen(f.Type(), seen) {
				return false
			}
		}
		return true
	case *types.Array:
		return strictSeen(u.Elem(), seen)
	case *types.Interface:
		// A type parameter's constraint: whether every type of its set
		// is strictly comparable. Of an interface type, none is.
		return u.IsComparable()
	}
	return false
}

func isZero(tv types.TypeAndValue) bool {
	return tv.Value != nil && tv.Value.Kind() != constant.Unknown && constant.Sign(tv.Value) == 0
}

// zeroBefore reports whether x op= y (s) holds x's zero value as it adds y:
// the statement before s, in its list, declares x with its zero value (var
// x int, x := 0, x := ""), and nothing writes x since: y has no side
// effects, nor has a later initializer of the same var declaration.
func (c *collector) zeroBefore(s *ast.AssignStmt) bool {
	id, ok := s.Lhs[0].(*ast.Ident)
	obj := c.info.Uses[id]
	if !ok || obj == nil || !c.sideEffectFree(s.Rhs[0]) {
		return false
	}
	var list []ast.Stmt
	switch p := c.parent(0).(type) {
	case *ast.BlockStmt:
		list = p.List
	case *ast.CaseClause:
		list = p.Body
	case *ast.CommClause:
		list = p.Body
	}
	i := slices.Index(list, ast.Stmt(s))
	if i < 1 {
		return false
	}
	zero := func(e ast.Expr) bool {
		tv := c.info.Types[e]
		if tv.Value != nil && tv.Value.Kind() == constant.String {
			return constant.StringVal(tv.Value) == ""
		}
		return isZero(tv)
	}
	switch prev := list[i-1].(type) {
	case *ast.DeclStmt:
		if gd, ok := prev.Decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
			for k, sp := range gd.Specs {
				vs := sp.(*ast.ValueSpec)
				for j, n := range vs.Names {
					if c.info.Defs[n] == obj {
						for _, later := range gd.Specs[k+1:] {
							if slices.ContainsFunc(later.(*ast.ValueSpec).Values, func(e ast.Expr) bool { return !c.sideEffectFree(e) }) {
								return false
							}
						}
						return len(vs.Values) == 0 || len(vs.Values) == len(vs.Names) && zero(vs.Values[j])
					}
				}
			}
		}
	case *ast.AssignStmt:
		if prev.Tok == token.DEFINE && len(prev.Lhs) == len(prev.Rhs) {
			for j, l := range prev.Lhs {
				if lid, ok := l.(*ast.Ident); ok && c.info.Defs[lid] == obj {
					return zero(prev.Rhs[j])
				}
			}
		}
	}
	return false
}

var (
	// assignOps swap an assignment's operator as arithOps and bitOps do the
	// binary operator's.
	assignOps = map[token.Token]token.Token{
		token.ADD_ASSIGN: token.SUB_ASSIGN, token.SUB_ASSIGN: token.ADD_ASSIGN,
		token.MUL_ASSIGN: token.QUO_ASSIGN, token.QUO_ASSIGN: token.MUL_ASSIGN, token.REM_ASSIGN: token.MUL_ASSIGN,
		token.AND_ASSIGN: token.OR_ASSIGN, token.OR_ASSIGN: token.AND_ASSIGN, token.XOR_ASSIGN: token.OR_ASSIGN,
		token.AND_NOT_ASSIGN: token.AND_ASSIGN, token.SHL_ASSIGN: token.SHR_ASSIGN, token.SHR_ASSIGN: token.SHL_ASSIGN,
	}
	arithOps = map[token.Token][]token.Token{
		token.ADD: {token.SUB}, token.SUB: {token.ADD},
		token.MUL: {token.QUO}, token.QUO: {token.MUL}, token.REM: {token.MUL},
	}
	bitOps = map[token.Token][]token.Token{
		token.AND: {token.OR}, token.OR: {token.AND}, token.XOR: {token.OR},
		token.AND_NOT: {token.AND}, token.SHL: {token.SHR}, token.SHR: {token.SHL},
	}
	cmpOps = map[token.Token][]token.Token{
		token.LSS: {token.LEQ, token.GEQ}, token.LEQ: {token.LSS, token.GTR},
		token.GTR: {token.GEQ, token.LEQ}, token.GEQ: {token.GTR, token.LSS},
		token.EQL: {token.NEQ}, token.NEQ: {token.EQL},
	}
)

// expr creates the expression site of e, if any mutator applies.
func (c *collector) expr(e ast.Expr, tv types.TypeAndValue) {
	if c.noSite[e] || c.containsRecover(e) {
		return
	}
	cond := c.conds[e]
	var s *site
	var vs []variant
	switch x := e.(type) {
	case *ast.BinaryExpr:
		if x.Op == token.LAND || x.Op == token.LOR {
			to := token.LOR
			if x.Op == token.LOR {
				to = token.LAND
			}
			// The same tokens, and no call: two calls written alike are
			// apart, which a callee can see (runtime.Caller). Nor is a
			// panic on another line the same (a recover can read where).
			same := tokenHash(c.src(x.Y)) == tokenHash(c.src(x.X)) && c.sideEffectFree(x.X)
			// What may panic includes every call and receive: what has side
			// effects.
			if same && c.panicFree(x.X) {
				// a && a: a || a and a are the same program; a condition
				// set to true or false is not.
				break
			}
			s = c.newSite(skLogical, x)
			s.op, s.lines = x.Op, true
			s.ops = []*operand{c.operand(x.X), c.operand(x.Y)}
			// Swapping the operator, or leaving an operand out, changes whether
			// the right operand is evaluated: equal values decide nothing if it
			// has side effects, and its panic is a difference (mayPanic). The
			// right operand alone leaves the left one out, whose side effects
			// and panic are then differences too. Each operand left out tells
			// whether the tests show the other one matters.
			weak := c.sideEffectFree(x.Y)
			s.mayPanic = !c.panicFree(x.Y) || !c.panicFree(x.X)
			vs = append(vs,
				variant{mutator: "LogicalOperator", display: c.text(x.X) + " " + to.String() + " " + c.text(x.Y), repl: c.swapRepl(x, to), op: to, weak: weak},
				variant{mutator: "LogicalOperator", display: c.text(x.X), drop: true, weak: weak})
			if !same || !c.panicFree(x.X) && c.multiline(x) { // a && a: the same program
				vs = append(vs, variant{mutator: "LogicalOperator", display: c.text(x.Y), right: true, weak: weak && c.sideEffectFree(x.X)})
			}
			break
		}
		// Every binary operator but && and || is in one of the tables; %
		// and the bitwise operators take integers only.
		var tos []token.Token
		var mut string
		switch {
		case arithOps[x.Op] != nil:
			if !c.sets.isNumeric(c.info.TypeOf(x.X)) { // + of strings
				return
			}
			tos, mut = arithOps[x.Op], "ArithmeticOperator"
		case bitOps[x.Op] != nil:
			tos, mut = bitOps[x.Op], "BitwiseOperator"
		case cmpOps[x.Op] != nil:
			tos, mut = cmpOps[x.Op], "EqualityOperator"
		}
		s = c.newSite(skBinary, x)
		s.op = x.Op
		s.ops = []*operand{c.operand(x.X), c.operand(x.Y)}
		t, tx, ty := c.info.TypeOf(x), c.info.TypeOf(x.X), c.info.TypeOf(x.Y)
		s.lines = c.opPanicFree(x.Op, t, tx, ty)
		for _, to := range tos {
			s.lines = s.lines && c.opPanicFree(to, t, tx, ty)
		}
		// An integer division by zero panics. A float one does not, but
		// only weak variants, of integers here, get the panic guard and the
		// guard of the probe.
		s.mayPanic = x.Op == token.QUO || x.Op == token.REM
		for _, to := range tos {
			if to != token.QUO || !isZero(c.info.Types[x.Y]) { // not a * 0 -> a / 0
				vs = append(vs, variant{mutator: mut, display: c.text(x.X) + " " + to.String() + " " + c.text(x.Y), repl: c.swapRepl(x, to), op: to, weak: true, guard: to == token.QUO})
			}
		}
	case *ast.UnaryExpr:
		switch x.Op {
		case token.NOT, token.SUB, token.XOR:
		default:
			return
		}
		s = c.newSite(skUnary, x)
		s.op, s.lines = x.Op, true
		s.ops = []*operand{c.operand(x.X)}
		mut := "UnaryOperator"
		if x.Op == token.NOT {
			mut = "BooleanLiteral"
		}
		vs = append(vs, variant{mutator: mut, display: c.text(x.X), drop: true, weak: true})
	case *ast.CallExpr:
		s, vs = c.callSite(x)
	case *ast.CompositeLit:
		c.compositeLit(x, tv)
		return
	}
	if cond != 0 {
		if s == nil {
			s = c.newSite(skCond, e)
			s.ops = []*operand{c.operand(e)}
			s.lines = true
		}
		s.mayPanic = !c.panicFree(e) // so does the site's own, if any
		// A constant condition skips evaluating the expression: equal values
		// decide nothing if it has side effects.
		weak := c.sideEffectFree(e)
		if cond == condIf {
			vs = append(vs, variant{mutator: "ConditionalExpression", display: "true", early: c.boolLit(e.Pos(), true), weak: weak})
		}
		vs = append(vs, variant{mutator: "ConditionalExpression", display: "false", early: c.boolLit(e.Pos(), false), weak: weak})
	}
	if len(vs) == 0 { // or s is nil
		return
	}
	if !c.sets.observable(tv.Type) {
		for i := range vs {
			vs[i].weak = false
		}
	}
	typ, needs, ok := c.typeExpr(tv.Type, e.Pos())
	if !ok {
		return
	}
	s.typ = typ
	canName := len(needs) == 0
	for i := range vs {
		if vs[i].repl != "" {
			continue
		}
		switch {
		case vs[i].early != "":
			vs[i].repl = c.valueRepl(e, vs[i].early, tv.Type, typ, canName)
		case s.kind == skLogical && vs[i].drop:
			vs[i].repl = c.aloneRepl(e.(*ast.BinaryExpr), false, tv, typ, canName)
		case s.kind == skLogical && vs[i].right:
			vs[i].repl = c.aloneRepl(e.(*ast.BinaryExpr), true, tv, typ, canName)
		case s.kind == skUnary && vs[i].drop:
			vs[i].repl = c.keptRepl(e, e.(*ast.UnaryExpr).X, typ, canName)
		case s.kind == skCall && vs[i].drop:
			vs[i].repl = c.keptRepl(e, e.(*ast.CallExpr).Args[0], typ, canName)
		}
	}
	c.addVariants(s, e, needs, vs...)
}

// compositeLit empties a composite literal that has elements and its type
// written out ([]int{1, 2} → []int{}, T{X: 1} → T{}): that the tests look at
// what it holds. Not the operand of &, which a call's result cannot be, nor
// one returned beside an error that is not nil.
func (c *collector) compositeLit(x *ast.CompositeLit, tv types.TypeAndValue) {
	if x.Type == nil || len(x.Elts) == 0 || c.besideError(x) || c.zeroElements(x, tv.Type) {
		return
	}
	for up := 0; ; up++ {
		p := c.parent(up)
		if _, ok := p.(*ast.ParenExpr); ok {
			continue
		}
		if u, ok := p.(*ast.UnaryExpr); ok && u.Op == token.AND {
			return
		}
		break
	}
	typ, needs, ok := c.typeExpr(tv.Type, x.Pos())
	if !ok {
		return
	}
	s := c.newSite(skLiteral, x)
	s.typ = typ
	// The type as typeExpr writes it: [...]T{a, b} is a [2]T.
	c.addVariants(s, x, needs, variant{mutator: "CompositeLiteral", display: typ + "{}", text: typ + "{}", repl: c.emptyRepl(x, tv.Type, typ, len(needs) == 0)})
}

// zeroElements reports whether x, of a struct or an array type t, gives its
// elements their zero values (S{X: 0}, [2]string{"", ""}): it is t{}. A
// constant put into an interface is not the interface's zero value (nil);
// into a type parameter (or an alias of one), it is a value of each type of
// its set, where no interface is: a constant or nil is put into one only
// when its constraint lists types (not into T any, nor T comparable).
func (c *collector) zeroElements(x *ast.CompositeLit, t types.Type) bool {
	var into func(i int, key ast.Expr) types.Type // the element's type
	switch u := t.Underlying().(type) {
	case *types.Struct:
		into = func(i int, key ast.Expr) types.Type {
			if key != nil {
				return c.info.Uses[key.(*ast.Ident)].Type() // the field
			}
			return u.Field(i).Type()
		}
	case *types.Array:
		into = func(int, ast.Expr) types.Type { return u.Elem() }
	default:
		return false // a slice or a map has a length
	}
	for i, e := range x.Elts {
		var key ast.Expr
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			key, e = kv.Key, kv.Value
		}
		tv := c.info.Types[e]
		et := into(i, key)
		_, param := types.Unalias(et).(*types.TypeParam) // takes a constant: no interface is in its set
		switch {
		case types.IsInterface(et) && !param && !tv.IsNil():
			return false
		case tv.IsNil():
		case tv.Value == nil:
			return false
		case tv.Value.Kind() == constant.String:
			if constant.StringVal(tv.Value) != "" {
				return false
			}
		case tv.Value.Kind() == constant.Bool:
			if constant.BoolVal(tv.Value) {
				return false
			}
		case !isZero(tv):
			return false
		}
	}
	return true
}

var pureBuiltins = map[string]bool{"len": true, "cap": true, "min": true, "max": true, "real": true, "imag": true, "complex": true}

// sideEffectFree reports whether evaluating e calls no function (other than
// conversions and pure builtins) and receives from no channel. Panics, such
// as a nil dereference, are not considered.
func (c *collector) sideEffectFree(e ast.Expr) bool {
	free := true
	ast.Inspect(e, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.UnaryExpr:
			if n.Op == token.ARROW {
				free = false
			}
		case *ast.CallExpr:
			if c.info.Types[n.Fun].IsType() {
				return true // a conversion
			}
			id, _ := ast.Unparen(n.Fun).(*ast.Ident)
			if b, ok := c.info.Uses[id].(*types.Builtin); ok && pureBuiltins[b.Name()] {
				return true
			}
			free = false
		}
		return free
	})
	return free
}

// panicFree reports whether evaluating e cannot panic: no index, dereference,
// type assertion, call, integer division, shift or comparison of values that
// are not basic. It errs on the side of false.
func (c *collector) panicFree(e ast.Expr) bool {
	if c.info.Types[e].Value != nil { // a constant
		return true
	}
	switch e := e.(type) {
	case *ast.Ident:
		return true
	case *ast.ParenExpr:
		return c.panicFree(e.X)
	case *ast.UnaryExpr:
		return e.Op != token.ARROW && c.panicFree(e.X)
	case *ast.BinaryExpr:
		return c.opPanicFree(e.Op, c.info.TypeOf(e), c.info.TypeOf(e.X), c.info.TypeOf(e.Y)) && c.panicFree(e.X) && c.panicFree(e.Y)
	case *ast.SelectorExpr:
		if sel := c.info.Selections[e]; sel != nil {
			return sel.Kind() == types.FieldVal && !sel.Indirect() && c.panicFree(e.X)
		}
		_, ok := c.info.Uses[e.Sel].(*types.Var)
		return ok
	}
	return false
}

// opPanicFree reports whether the binary operator op cannot panic on
// operands of types x and y, with a result of type t: an integer division
// can, of a type parameter's type set too, a shift can (a negative count),
// a comparison of values that are not basic can (an interface's).
func (c *collector) opPanicFree(op token.Token, t, x, y types.Type) bool {
	switch op {
	case token.QUO, token.REM:
		return c.sets.allBasic(t, types.IsFloat|types.IsComplex)
	case token.SHL, token.SHR:
		return false
	case token.EQL, token.NEQ, token.LSS, token.LEQ, token.GTR, token.GEQ:
		return underBasic(x) != nil && underBasic(y) != nil
	}
	return true
}

// multiline reports whether n spans more than one line.
func (c *collector) multiline(n ast.Node) bool {
	return c.line(n.Pos()) != c.line(n.End())
}

func (c *collector) containsRecover(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			id, _ := ast.Unparen(call.Fun).(*ast.Ident)
			if b, ok := c.info.Uses[id].(*types.Builtin); ok && b.Name() == "recover" {
				found = true
			}
		}
		_, lit := n.(*ast.FuncLit) // its recover is its own
		return !lit
	})
	return found
}

var (
	callSwaps = map[string]string{
		"strings.HasPrefix": "HasSuffix", "strings.HasSuffix": "HasPrefix",
		"strings.ToUpper": "ToLower", "strings.ToLower": "ToUpper",
		"strings.Index": "LastIndex", "strings.LastIndex": "Index",
		"strings.IndexByte": "LastIndexByte", "strings.LastIndexByte": "IndexByte",
		"strings.IndexAny": "LastIndexAny", "strings.LastIndexAny": "IndexAny",
		"strings.TrimPrefix": "TrimSuffix", "strings.TrimSuffix": "TrimPrefix",
		"bytes.HasPrefix": "HasSuffix", "bytes.HasSuffix": "HasPrefix",
		"bytes.ToUpper": "ToLower", "bytes.ToLower": "ToUpper",
		"bytes.Index": "LastIndex", "bytes.LastIndex": "Index",
		"bytes.TrimPrefix": "TrimSuffix", "bytes.TrimSuffix": "TrimPrefix",
		"math.Min": "Max", "math.Max": "Min", "math.Floor": "Ceil", "math.Ceil": "Floor",
		"slices.Min": "Max", "slices.Max": "Min",
	}
	callDrops = map[string]bool{
		"strings.TrimSpace": true, "strings.Trim": true, "strings.TrimLeft": true, "strings.TrimRight": true,
		"strings.TrimPrefix": true, "strings.TrimSuffix": true, "strings.TrimFunc": true,
		"bytes.TrimSpace": true,
	}
)

// emptyArg reports whether e, given for a parameter of type param, is
// written as the empty string or as a slice of no bytes: a constant "", nil,
// []byte{}, []byte("").
func (c *collector) emptyArg(e ast.Expr, param types.Type) bool {
	if v := c.info.Types[e].Value; v != nil {
		return v.Kind() == constant.String && constant.StringVal(v) == ""
	}
	if _, slice := param.Underlying().(*types.Slice); !slice {
		return false // a nil function is none: strings.TrimFunc(s, nil) panics
	}
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		_, isNil := c.info.Uses[e].(*types.Nil)
		return isNil
	case *ast.CompositeLit:
		return len(e.Elts) == 0
	case *ast.CallExpr: // a conversion, which has one argument
		return c.info.Types[e.Fun].IsType() && c.emptyArg(e.Args[0], param)
	}
	return false
}

func (c *collector) callSite(x *ast.CallExpr) (*site, []variant) {
	if len(x.Args) == 1 {
		if _, ok := c.info.TypeOf(x.Args[0]).(*types.Tuple); ok {
			return nil, nil // f(g()), g's results: no operand to hold them
		}
	}
	var vs []variant
	mayPanic, lines := false, false
	// None of the functions here is variadic (nor are min and max for a
	// call with ...): their calls have no ... to keep.
	args := func() string {
		var parts []string
		for _, a := range x.Args {
			parts = append(parts, c.text(a))
		}
		return strings.Join(parts, ", ")
	}
	// slices.Min[[]int]: the type arguments kept, as shown (targs) and in
	// the code (ctargs).
	fun, targs, ctargs := ast.Unparen(x.Fun), "", ""
	switch ix := fun.(type) {
	case *ast.IndexExpr:
		fun, targs = ix.X, "["+c.text(ix.Index)+"]"
		ctargs = "[" + code(c.src(ix.Index)) + "]"
	case *ast.IndexListExpr:
		var parts, cparts []string
		for _, t := range ix.Indices {
			parts = append(parts, c.text(t))
			cparts = append(cparts, code(c.src(t)))
		}
		fun, targs = ix.X, "["+strings.Join(parts, ", ")+"]"
		ctargs = "[" + strings.Join(cparts, ", ") + "]"
	}
	switch f := fun.(type) {
	case *ast.Ident:
		b, ok := c.info.Uses[f].(*types.Builtin)
		if !ok || (b.Name() != "min" && b.Name() != "max") || len(x.Args) < 2 {
			return nil, nil
		}
		to := "max"
		if b.Name() == "max" {
			to = "min"
		}
		// The other one is predeclared: found, unless a declaration of the
		// same name hides it, here or in the package's test files.
		if _, o := c.scopeAt(x.Pos()).LookupParent(to, x.Pos()); o.Parent() != types.Universe || c.pkg.Hidden[to] {
			return nil, nil
		}
		vs = append(vs, variant{mutator: "MethodExpression", display: to + "(" + args() + ")", repl: c.calleeRepl(x, f, to), fun: to, weak: true})
		lines = true // a builtin, no frame
	case *ast.SelectorExpr:
		// A function of another package (pkg.Fn); a method has no package
		// name before it.
		id, _ := f.X.(*ast.Ident)
		pn, ok := c.info.Uses[id].(*types.PkgName)
		if !ok {
			return nil, nil
		}
		name := f.Sel.Name
		full := pn.Imported().Path() + "." + name
		to, swap := callSwaps[full]
		if !swap && !callDrops[full] {
			return nil, nil
		}
		// strings.TrimPrefix(s, ""), TrimSuffix(s, "") and s are the same,
		// and so with the empty slice of bytes; no element is one of none,
		// IndexAny(s, "") (Equivalent.lean: trim_empty_affix,
		// trim_empty_cutset, index_any_empty). TestCallTablesSameProgram
		// asks Go, for every function of the tables: each is a declared
		// function, and has two parameters where it is given two arguments.
		empty := len(x.Args) == 2 && c.emptyArg(x.Args[1], c.info.TypeOf(f).(*types.Signature).Params().At(1).Type())
		same := empty && (strings.HasPrefix(name, "Has") || strings.HasPrefix(name, "Trim") || strings.HasSuffix(name, "IndexAny"))
		if swap && !same {
			vs = append(vs, variant{mutator: "MethodExpression", display: id.Name + "." + to + targs + "(" + args() + ")", repl: c.calleeRepl(x, f.Sel, to), fun: id.Name + "." + to + ctargs, weak: true})
			// slices.Min of an empty slice panics, with its own name.
			mayPanic = full == "slices.Min" || full == "slices.Max"
		}
		if callDrops[full] && !empty {
			// The variant skips the call and its second argument, if any
			// (none takes more). None of these is a swap that may panic.
			weak := full != "strings.TrimFunc"
			if len(x.Args) == 2 {
				weak = weak && c.sideEffectFree(x.Args[1])
				mayPanic = !c.panicFree(x.Args[1])
			}
			vs = append(vs, variant{mutator: "MethodExpression", display: c.text(x.Args[0]), drop: true, weak: weak})
		}
	}
	if len(vs) == 0 {
		return nil, nil
	}
	s := c.newSite(skCall, x)
	s.mayPanic, s.lines = mayPanic, lines
	s.fun = code(c.src(x.Fun))
	for _, a := range x.Args {
		s.ops = append(s.ops, c.operand(a))
	}
	return s, vs
}

// literal handles constant nodes: literals and named constants used in a
// non-constant context.
func (c *collector) literal(e ast.Expr, tv types.TypeAndValue) {
	if c.besideError(e) {
		return
	}
	vs := c.literalVariants(e, tv)
	if vs = c.notOtherCase(e, vs); len(vs) == 0 {
		return
	}
	for i := 0; ; i++ {
		p := c.parent(i)
		if _, ok := p.(*ast.ParenExpr); ok {
			continue
		}
		if pe, ok := p.(ast.Expr); ok {
			if ptv, ok := c.info.Types[pe]; ok && ptv.Value != nil {
				return
			}
		}
		break
	}
	typ, needs, ok := c.typeExpr(tv.Type, e.Pos())
	if !ok {
		return
	}
	s := c.newSite(skLiteral, e)
	s.typ = typ
	canName := len(needs) == 0
	for i := range vs {
		vs[i].repl = c.valueRepl(e, vs[i].text, tv.Type, typ, canName)
	}
	c.addVariants(s, e, needs, vs...)
}

// literalVariants are the values NumberLiteral, StringLiteral,
// BooleanLiteral and NamedConstant give the constant node e.
func (c *collector) literalVariants(e ast.Expr, tv types.TypeAndValue) []variant {
	switch x := e.(type) {
	case *ast.BasicLit:
		switch {
		case x.Kind == token.INT || x.Kind == token.FLOAT:
			// By the number's type, not by how it is written: 255.0 as a
			// uint8 is an integer, 100000000 as a float32 a float.
			switch tv.Value.Kind() {
			case constant.Int:
				return c.numberVariants(e, tv)
			case constant.Float:
				return floatVariants(tv)
			}
			return nil // 1 or 1.5 as a complex128
		case x.Kind != token.STRING || c.messageArg(e):
			return nil
		case constant.StringVal(tv.Value) == "":
			return []variant{{mutator: "StringLiteral", display: `"gomutator"`, text: `"gomutator"`}}
		}
		return []variant{{mutator: "StringLiteral", display: `""`, text: `""`}}
	case *ast.Ident:
		obj, ok := c.info.Uses[x].(*types.Const)
		if ok && obj.Parent() != types.Universe {
			return c.namedConstant(e, obj, tv)
		}
		if !ok || (x.Name != "true" && x.Name != "false") {
			return nil
		}
		val := x.Name != "true"
		disp := strconv.FormatBool(val)
		return []variant{{mutator: "BooleanLiteral", display: disp, text: c.boolLit(e.Pos(), val)}}
	case *ast.SelectorExpr:
		if obj, ok := c.info.Uses[x.Sel].(*types.Const); ok {
			return c.namedConstant(e, obj, tv)
		}
	}
	return nil
}

// messageArg reports whether e is an argument of errors.New, fmt.Errorf or
// panic, or a usage text (a parameter named usage, as in flag): mutating
// messages is mostly noise.
func (c *collector) messageArg(e ast.Expr) bool {
	call, ok := c.parent(0).(*ast.CallExpr)
	if !ok || c.opts.MutateNoise {
		return false
	}
	if fn := c.callee(call); fn != nil {
		params := fn.Type().(*types.Signature).Params()
		if i := slices.Index(call.Args, e); i >= 0 && i < params.Len() && params.At(i).Name() == "usage" {
			return true
		}
	}
	switch f := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		b, ok := c.info.Uses[f].(*types.Builtin)
		return ok && b.Name() == "panic"
	case *ast.SelectorExpr:
		fn, ok := c.info.Uses[f.Sel].(*types.Func)
		if !ok || fn.Pkg() == nil {
			return false
		}
		full := fn.Pkg().Path() + "." + fn.Name()
		return full == "errors.New" || full == "fmt.Errorf"
	}
	return false
}

func (c *collector) callee(call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	for {
		switch x := fun.(type) {
		case *ast.IndexExpr:
			fun = x.X
			continue
		case *ast.IndexListExpr:
			fun = x.X
			continue
		}
		break
	}
	switch f := fun.(type) {
	case *ast.Ident:
		fn, _ := c.info.Uses[f].(*types.Func)
		return fn
	case *ast.SelectorExpr:
		fn, _ := c.info.Uses[f.Sel].(*types.Func)
		return fn
	}
	return nil
}

// errValue stands for the runtime's injected error in function-value mutants.
const errValue = "errors.New(\"gomutator\")"

var keepCalls = map[string]bool{
	"Close": true, "Flush": true, "Sync": true, "Unlock": true, "RUnlock": true, "Done": true, "Grow": true,
}

// removable reports whether a call statement may be removed.
func (c *collector) removable(call *ast.CallExpr) bool {
	fun := ast.Unparen(call.Fun)
	if id, ok := fun.(*ast.Ident); ok {
		if b, ok := c.info.Uses[id].(*types.Builtin); ok {
			// print and println statements are logging, left out before.
			return b.Name() != "panic" && b.Name() != "recover"
		}
	}
	if t := c.info.TypeOf(fun); t != nil {
		if n, ok := types.Unalias(t).(*types.Named); ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == "context" && n.Obj().Name() == "CancelFunc" {
			return false
		}
	}
	fn := c.callee(call)
	if fn == nil {
		return true
	}
	if keepCalls[fn.Name()] {
		return false
	}
	if fn.Pkg() != nil {
		switch fn.Pkg().Path() + "." + fn.Name() {
		case "os.Exit", "runtime.Goexit":
			return false
		}
	}
	return true
}

// fnValue adds the function-level mutants of d to its entry site: return
// fixed values (or return at once) before the body runs.
func (c *collector) fnValue(d *ast.FuncDecl, entry *site) {
	name := d.Name.Name
	if d.Recv == nil && (name == "init" || name == "main" || name == "TestMain") {
		return
	}
	if len(d.Body.List) == 0 || c.aridBlock(d.Body) {
		return
	}
	res := c.info.Defs[d.Name].(*types.Func).Signature().Results()
	var vs []variant
	var needs []string
	var single string // the body's only statement, a return
	// A function that returns one constant (it has one result): neither what
	// it returns already (return 1.0: not return 1) nor what a literal
	// mutator makes of it (return 0: NumberLiteral's 1 and -1).
	var taken []constant.Value
	if len(d.Body.List) == 1 {
		if r, ok := d.Body.List[0].(*ast.ReturnStmt); ok {
			var parts []string
			for _, e := range r.Results {
				parts = append(parts, c.text(e))
			}
			single = "return " + strings.Join(parts, ", ")
			if len(r.Results) == 0 {
				return
			}
			if tv := c.info.Types[r.Results[0]]; len(r.Results) == 1 && tv.Value != nil {
				taken = append(taken, tv.Value)
				for _, v := range c.literalVariants(r.Results[0], tv) {
					if !c.opts.ExcludeMutators[v.mutator] && !c.ignores(r.Results[0], v.mutator) {
						taken = append(taken, literalValue(v.text))
					}
				}
			}
		}
	}
	pos := d.Body.Lbrace
	// At most three variants: a type has three candidates at most, and
	// with an error last, two are taken before the error's
	// (spec/GomutatorSpec/Impossible.lean, seen_lt_three and errLoop_lt_three).
	add := func(vals []string) {
		display := "return " + strings.Join(vals, ", ")
		if display == single || slices.ContainsFunc(taken, func(x constant.Value) bool { return sameConst(literalValue(vals[0]), x) }) {
			return
		}
		text := strings.ReplaceAll(display, errValue, c.pfx+"rt.Err")
		vs = append(vs, variant{mutator: "FnValue", display: display, text: text})
	}
	if res.Len() == 0 {
		vs = append(vs, variant{mutator: "FnValue", display: "return", text: "return"})
	} else {
		zeros := make([]string, res.Len())
		for i := 0; i < res.Len(); i++ {
			z, zn, ok := c.zero(res.At(i).Type(), pos)
			if !ok {
				return
			}
			zeros[i] = z
			needs = append(needs, zn...)
		}
		last := res.At(res.Len() - 1).Type()
		errLast := types.Identical(last, types.Universe.Lookup("error").Type())
		if res.Len() == 1 && errLast {
			add([]string{"nil"})
			add([]string{errValue})
		} else {
			for _, cand := range c.candidates(res.At(0).Type()) {
				add(append([]string{cand}, zeros[1:]...)) // an error last is nil, its zero
				if errLast && len(vs) >= 2 {
					break
				}
			}
			if errLast {
				vals := append([]string(nil), zeros...)
				vals[len(vals)-1] = errValue
				add(vals)
			}
		}
	}
	c.addVariants(entry, d, needs, vs...)
}

// candidates are the values a function-value mutant returns for type t.
func (c *collector) candidates(t types.Type) []string {
	if _, ok := t.(*types.TypeParam); ok {
		// Values of every type of its type set.
		switch {
		case c.sets.allBasic(t, types.IsBoolean):
			return []string{"true", "false"}
		case c.sets.allBasic(t, types.IsString):
			return []string{`""`, `"xyzzy"`}
		case c.sets.allBasic(t, types.IsNumeric):
			return []string{"0", "1"}
		}
		return nil
	}
	if types.Identical(t, types.Universe.Lookup("error").Type()) {
		return []string{"nil", errValue}
	}
	switch u := t.Underlying().(type) {
	case *types.Basic:
		switch {
		case u.Info()&types.IsBoolean != 0:
			return []string{"true", "false"}
		case u.Info()&types.IsUnsigned != 0:
			return []string{"0", "1"}
		case u.Info()&types.IsInteger != 0:
			return []string{"0", "1", "-1"}
		case u.Info()&types.IsFloat != 0:
			return []string{"0", "1"}
		case u.Info()&types.IsString != 0:
			return []string{`""`, `"xyzzy"`}
		}
	case *types.Pointer, *types.Slice, *types.Map, *types.Chan, *types.Signature, *types.Interface:
		return []string{"nil"}
	}
	return nil
}

// zero returns the zero value of t as source valid at pos.
func (c *collector) zero(t types.Type, pos token.Pos) (string, []string, bool) {
	if _, ok := t.(*types.TypeParam); !ok {
		switch u := t.Underlying().(type) {
		case *types.Basic:
			switch {
			case u.Info()&types.IsBoolean != 0:
				return "false", nil, true
			case u.Info()&types.IsString != 0:
				return `""`, nil, true
			case u.Info()&types.IsNumeric != 0:
				return "0", nil, true
			}
		case *types.Pointer, *types.Slice, *types.Map, *types.Chan, *types.Signature, *types.Interface:
			return "nil", nil, true
		}
	}
	s, needs, ok := c.typeExpr(t, pos)
	if !ok {
		return "", nil, false
	}
	return "*new(" + s + ")", needs, true
}

// finalize decides how each operand is evaluated, and drops sites whose
// operands cannot be written.
func (c *collector) finalize() {
	byStart := slices.Clone(c.sites)
	slices.SortStableFunc(byStart, func(a, b *site) int { return a.start - b.start })
	var live []*site
	for _, s := range c.sites {
		if c.operands(s, byStart) {
			live = append(live, s)
		}
	}
	c.sites = live
}

// operands decides how the operands of s are evaluated, and reports whether
// they can be written. The other sites need not be decided first: the only
// sites inside an operand that could be written inline (a constant, a
// variable, a field of one) are the literal it is, which has no operands.
func (c *collector) operands(s *site, byStart []*site) bool {
	if s.kind == skReturn {
		// Returned values are written out as they are (so are the left
		// sides of assignments, which are no constants).
		return true
	}
	multiline := bytes.ContainsRune(c.file.Src[s.start:s.end], '\n')
	for _, op := range s.ops {
		// An inlined operand is written several times: it must have no
		// sites and no line breaks (lines are kept). Where the operands
		// are on lines of their own (s.lines), it is written on the line
		// of the operand after it: it must not panic there.
		if op.pure && !hasSites(byStart, op.a, op.b, s) && !bytes.ContainsRune(c.file.Src[op.a:op.b], '\n') &&
			(!s.lines || !multiline || c.panicFree(op.expr)) {
			op.inline = true
			continue
		}
		if s.kind == skLogical {
			// An operand of && or || has the type of the result.
			op.lazy = s.typ
			continue
		}
		tv := c.info.Types[op.expr]
		if tv.Value != nil || untypedShift(c.info, op.expr) {
			t, needs, ok := c.typeExpr(tv.Type, op.expr.Pos())
			if !ok {
				return false
			}
			op.decl = t
			s.needs = append(s.needs, needs...)
		}
	}
	return true
}

// hasSites reports whether a site other than self lies within a..b (a
// literal: see operands); byStart are the sites by their start.
func hasSites(byStart []*site, a, b int, self *site) bool {
	for _, t := range startingIn(byStart, a, b) {
		if t != self && t.end <= b {
			return true
		}
	}
	return false
}

// startingIn returns the sites of byStart (sorted by their start) that start
// in a..b.
func startingIn(byStart []*site, a, b int) []*site {
	i := sort.Search(len(byStart), func(i int) bool { return byStart[i].start >= a })
	j := i + sort.Search(len(byStart)-i, func(k int) bool { return byStart[i+k].start > b })
	return byStart[i:j]
}

// untypedShift reports whether e shifts a constant (1 << n): it has the type
// its context gives the constant, which := would not. (An untyped operand of
// a shift is a constant: the untyped values that are not, comparisons,
// cannot be shifted.)
func untypedShift(info *types.Info, e ast.Expr) bool {
	b, ok := ast.Unparen(e).(*ast.BinaryExpr)
	return ok && (b.Op == token.SHL || b.Op == token.SHR) && info.Types[b.X].Value != nil
}

func itoa(i int) string { return strconv.Itoa(i) }

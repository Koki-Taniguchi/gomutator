package instrument

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// TestFunc is a test, fuzz target or example found in a test file.
type TestFunc struct {
	Name string `json:"name"`
	File string `json:"file"`
	Line int    `json:"line"`
	Hash string `json:"hash"`
}

// TestFileResult is the instrumentation of one _test.go file.
type TestFileResult struct {
	Rel         string
	Out         []byte // nil when the file needs no change
	Tests       []TestFunc
	HasTestMain bool
	// SupportHash hashes everything but the tests' own functions: helpers,
	// TestMain, types and variables. Benchmarks are left out (never run).
	SupportHash string
}

// insertion replaces src[at:end] (nothing when end is at) with text.
type insertion struct {
	at, end int
	text    string
}

// InstrumentTestFile makes the file's tests report to the runtime which test
// is running: Enter(t) at the start of every function taking a *testing.T or
// *testing.F (named if it has no name or is _), again after t.Parallel(),
// EnterName at the start of examples.
// The dry run's records are written when TestMain ends, so that they hold
// what its code after m.Run() reached: a deferred Flush for a TestMain that
// returns, and the code of every os.Exit wrapped in the runtime's Exiting,
// which writes them (when a deferred os.Exit runs, not at its defer). m.Run()
// is wrapped in Ran, which writes the records so far, for a TestMain that
// ends another way. It needs no type information.
func InstrumentTestFile(fset *token.FileSet, rel string, src []byte, f *ast.File, rtImport string) *TestFileResult {
	tf := fset.File(f.Pos())
	off := func(p token.Pos) int { return tf.Offset(p) }
	res := &TestFileResult{Rel: rel}
	testing, osName := "", ""
	for _, spec := range f.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		name := path.Base(p)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch p {
		case "testing":
			testing = name
		case "os":
			osName = name
		}
	}
	tt := testingTypesOf(f, testing)
	pfx := generatedPrefix(f, nil) // once: it walks the whole file
	rt := pfx + "rt"
	decls := declsOf(src)
	var ins []insertion
	add := func(at int, text string) {
		ins = append(ins, insertion{at: at, end: at, text: text})
	}
	// tParam returns the name of ft's *testing.T or *testing.F parameter
	// for Enter, naming it when it has none or is _ (and the other
	// parameters, which Go has all named or none): a test that recovers an
	// os.Exit(0) is in a test all the same. A test or fuzz target (top) has
	// one, however it is spelled.
	tParam := func(ft *ast.FuncType, top bool) string {
		for _, field := range ft.Params.List {
			if k := tt.ptr(field.Type); !top && k != "T" && k != "F" {
				continue
			}
			name := pfx + "t"
			if len(field.Names) == 0 {
				for _, p := range ft.Params.List {
					if p == field {
						add(off(p.Type.Pos()), name+" ")
					} else {
						add(off(p.Type.Pos()), "_ ")
					}
				}
				return name
			}
			for _, n := range field.Names {
				if n.Name != "_" {
					return n.Name
				}
			}
			ins = append(ins, insertion{at: off(field.Names[0].Pos()), end: off(field.Names[0].End()), text: name})
			return name
		}
		return ""
	}
	support := sha256.New()
	support.Write([]byte(f.Name.Name))
	support.Write([]byte(directivesHash(f, src, off)))
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			support.Write([]byte(tokenHash(src[off(d.Pos()):off(d.End())])))
			continue
		}
		kind := testKind(fd)
		switch kind {
		case "test", "fuzz", "example":
			h := tokenHash(src[off(fd.Pos()):off(fd.End())])
			if kind == "example" {
				h = exampleHash(h, fd, f.Comments)
			}
			res.Tests = append(res.Tests, TestFunc{
				Name: fd.Name.Name, File: rel, Line: tf.PositionFor(fd.Pos(), false).Line,
				Hash: h,
			})
		case "bench":
		default:
			support.Write([]byte(tokenHash(src[off(fd.Pos()):off(fd.End())])))
		}
		if fd.Body == nil {
			continue
		}
		if kind == "example" {
			add(off(fd.Body.Lbrace)+1, rt+".EnterName(\""+fd.Name.Name+"\"); ")
		}
		if fd.Recv == nil && fd.Name.Name == "TestMain" {
			res.HasTestMain = true
			add(off(fd.Body.Lbrace)+1, "defer "+rt+".Flush(); ")
		}
		ms := mParams(fd.Type, tt)
		// os.Exit of the import, m.Run of a *testing.M parameter: not of a
		// declaration that hides the name.
		osExit := func(call *ast.CallExpr) bool {
			return isCall(call, []string{osName}, "Exit", 1) && decls[off(call.Fun.(*ast.SelectorExpr).X.Pos())] == nil
		}
		mRun := func(call *ast.CallExpr) bool {
			if !isCall(call, ms, "Run", 0) {
				return false
			}
			field, ok := decls[off(call.Fun.(*ast.SelectorExpr).X.Pos())].(*ast.Field)
			return ok && tt.ptr(field.Type) == "M"
		}
		deferred := map[*ast.CallExpr]bool{}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.DeferStmt:
				if osExit(n.Call) {
					// A deferred call's argument is evaluated at the defer:
					// the records are written when the call runs.
					code := pfx + "code"
					ins = append(ins, insertion{at: off(n.Call.Pos()), end: off(n.Call.Lparen) + 1,
						text: "func(" + code + " int) { " + osName + ".Exit(" + rt + ".Exiting(" + code + ")) }("})
					deferred[n.Call] = true
				}
			case *ast.CallExpr:
				switch {
				case deferred[n]:
				case osExit(n):
					add(off(n.Args[0].Pos()), rt+".Exiting(")
					add(off(n.Args[0].End()), ")")
				case mRun(n):
					add(off(n.Pos()), rt+".Ran(")
					add(off(n.End()), ")")
				}
			}
			return true
		})
		ast.Inspect(fd, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if name := tParam(n.Type, kind == "test" || kind == "fuzz"); name != "" {
					add(off(n.Body.Lbrace)+1, rt+".Enter("+name+"); ")
				}
			case *ast.FuncLit:
				if name := tParam(n.Type, false); name != "" {
					add(off(n.Body.Lbrace)+1, rt+".Enter("+name+"); ")
				}
			case *ast.ExprStmt:
				call, ok := n.X.(*ast.CallExpr)
				if !ok || len(call.Args) != 0 {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Parallel" {
					return true
				}
				if x, ok := sel.X.(*ast.Ident); ok {
					add(off(n.Pos()), rt+".Pause("+x.Name+"); ")
					add(off(n.End()), "; "+rt+".Enter("+x.Name+")")
				}
			}
			return true
		})
	}
	res.SupportHash = hex.EncodeToString(support.Sum(nil)[:8])
	if len(ins) == 0 {
		return res
	}
	// In the order of the source; at one place, in the order added (the
	// outer call's text first). Nothing is inserted within what is replaced.
	sort.SliceStable(ins, func(i, j int) bool { return ins[i].at < ins[j].at })
	var b strings.Builder
	pos := off(f.Name.End())
	b.Write(src[:pos])
	b.WriteString("; import " + rt + " \"" + rtImport + "\"")
	for _, in := range ins {
		b.Write(src[pos:in.at])
		b.WriteString(in.text)
		pos = in.end
	}
	b.Write(src[pos:])
	res.Out = []byte(b.String())
	return res
}

// declsOf returns, by their offset, the declarations (an *ast.Field for a
// parameter) the identifiers of the file src (which parses) refer to among
// the file's own, by the parser's resolution: go/types would need the
// package. An import's name refers to none.
func declsOf(src []byte) map[int]any {
	fset := token.NewFileSet()
	f, _ := parser.ParseFile(fset, "", src, 0)
	out := map[int]any{}
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Obj != nil { //nolint:staticcheck // see above
			out[fset.Position(id.Pos()).Offset] = id.Obj.Decl //nolint:staticcheck // see above
		}
		return true
	})
	return out
}

// mParams are the names of ft's *testing.M parameters.
func mParams(ft *ast.FuncType, tt testingTypes) []string {
	var names []string
	if ft.Params == nil {
		return nil
	}
	for _, field := range ft.Params.List {
		if tt.ptr(field.Type) == "M" {
			for _, n := range field.Names {
				names = append(names, n.Name)
			}
		}
	}
	return names
}

// isCall reports whether call is x.name(...) with n arguments, x one of xs
// (an import named _ or . is not used so).
func isCall(call *ast.CallExpr, xs []string, name string, n int) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name || len(call.Args) != n {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && slices.Contains(xs, x.Name)
}

// testingTypes are a file's spellings of the testing package's T, F, M and
// B, without type information: x.T with x the testing import's name, T
// where testing is imported with a dot, and an alias the file declares of
// one (type T = testing.T).
type testingTypes struct {
	pkg     string            // the testing import's name: "." for a dot import, "" for none
	aliases map[string]string // an alias -> T, F, M or B
}

func testingTypesOf(f *ast.File, pkg string) testingTypes {
	tt := testingTypes{pkg: pkg, aliases: map[string]string{}}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.TYPE {
			continue
		}
		for _, sp := range gd.Specs {
			if ts := sp.(*ast.TypeSpec); ts.Assign.IsValid() {
				if k := tt.name(ts.Type); k != "" {
					tt.aliases[ts.Name.Name] = k
				}
			}
		}
	}
	return tt
}

// name returns which of testing's T, F, M and B t is, or "".
func (tt testingTypes) name(t ast.Expr) string {
	k := ""
	switch x := t.(type) {
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok && id.Name == tt.pkg {
			k = x.Sel.Name
		}
	case *ast.Ident:
		if k = tt.aliases[x.Name]; k == "" && tt.pkg == "." {
			k = x.Name
		}
	}
	if k != "T" && k != "F" && k != "M" && k != "B" {
		return ""
	}
	return k
}

// ptr returns which of testing's T, F, M and B t points to, or "".
func (tt testingTypes) ptr(t ast.Expr) string {
	if star, ok := t.(*ast.StarExpr); ok {
		return tt.name(star.X)
	}
	return ""
}

// exampleHash adds to an example's token hash h what go test compares its
// output with (exampleOutput), and whether it runs at all.
func exampleHash(h string, fd *ast.FuncDecl, comments []*ast.CommentGroup) string {
	if fd.Body == nil {
		return h
	}
	output, unordered, ok := exampleOutput(fd.Body, comments)
	if !ok {
		return h
	}
	sum := sha256.Sum256([]byte(h + "\x00" + strconv.FormatBool(unordered) + "\x00" + output))
	return hex.EncodeToString(sum[:8])
}

// outputPrefix starts the comment that holds an example's output (go/doc).
var outputPrefix = regexp.MustCompile(`(?i)^[[:space:]]*(unordered )?output:`)

// exampleOutput is what go test checks that an example prints, by go/doc's
// rules: the text after "Output:" or "Unordered output:" in the last comment
// of its body (ok: there is one, and the example runs), and whether in any
// order. comments are the file's, in order.
func exampleOutput(body *ast.BlockStmt, comments []*ast.CommentGroup) (output string, unordered, ok bool) {
	var last *ast.CommentGroup
	for i := sort.Search(len(comments), func(i int) bool { return comments[i].Pos() >= body.Pos() }); i < len(comments) && comments[i].End() <= body.End(); i++ {
		last = comments[i]
	}
	if last == nil {
		return "", false, false
	}
	text := last.Text()
	loc := outputPrefix.FindStringSubmatchIndex(text)
	if loc == nil {
		return "", false, false
	}
	text = strings.TrimLeft(text[loc[1]:], " ")
	return strings.TrimPrefix(text, "\n"), loc[2] >= 0, true
}

// testKind returns what go test takes fd for (cmd/go/internal/load's
// isTestFunc and go/doc's Examples): it looks at the spelling only, *T or
// *x.T, whatever x is (testing imported with a dot, under another name, an
// alias T): in a package that builds, a test's parameter is a *testing.T.
func testKind(fd *ast.FuncDecl) string {
	if fd.Recv != nil {
		return ""
	}
	name := fd.Name.Name
	params, results := fd.Type.Params.NumFields(), fd.Type.Results.NumFields()
	oneParam := func(typ string) bool {
		if params != 1 || results != 0 {
			return false
		}
		star, ok := fd.Type.Params.List[0].Type.(*ast.StarExpr)
		if !ok {
			return false
		}
		switch x := star.X.(type) {
		case *ast.Ident:
			return x.Name == typ
		case *ast.SelectorExpr:
			return x.Sel.Name == typ
		}
		return false
	}
	switch { // TestMain takes a *testing.M
	case isTestName(name, "Test") && oneParam("T"):
		return "test"
	case isTestName(name, "Fuzz") && oneParam("F"):
		return "fuzz"
	case isTestName(name, "Benchmark") && oneParam("B"):
		return "bench"
	case isTestName(name, "Example") && params == 0 && results == 0:
		return "example"
	}
	return ""
}

func isTestName(name, prefix string) bool {
	if !strings.HasPrefix(name, prefix) {
		return false
	}
	if len(name) == len(prefix) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(name[len(prefix):])
	return !unicode.IsLower(r)
}

// GeneratedTestMain is a test file that adds a TestMain to a package without
// one. It exits with Run's code, so that failing to write the records fails
// the run; m.Run() is wrapped in Ran, as in a TestMain of the test files.
func GeneratedTestMain(pkg, rtImport string) []byte {
	return []byte("package " + pkg + "\n\nimport (\n\t\"os\"\n\t\"testing\"\n\n\t_gmrt \"" + rtImport + "\"\n)\n\nfunc TestMain(m *testing.M) { os.Exit(_gmrt.Exiting(_gmrt.Ran(m.Run()))) }\n")
}

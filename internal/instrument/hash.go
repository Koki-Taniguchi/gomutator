package instrument

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/scanner"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// tokens calls f with the tokens of src, without comments. A semicolon
// written and one a line break inserts are the same token, ";", and one
// before a ")" or "}" or at the end, where Go lets it out, is left out: a
// block on one line and on several has the same tokens. A line break
// elsewhere inserts none, or changes the program (x := a / (b)() is not
// x := a(b)()); so does a semicolon written (switch f(); {}).
func tokens(src []byte, f func(tok token.Token, lit string)) {
	fs := token.NewFileSet()
	file := fs.AddFile("", -1, len(src))
	var s scanner.Scanner
	s.Init(file, src, nil, 0)
	semi := false
	for {
		_, tok, lit := s.Scan()
		if semi && tok != token.RPAREN && tok != token.RBRACE && tok != token.EOF {
			f(token.SEMICOLON, ";")
		}
		semi = tok == token.SEMICOLON
		switch {
		case tok == token.EOF:
			return
		case !semi:
			f(tok, lit)
		}
	}
}

// tokenHash hashes the tokens of src, so that comments and formatting do not
// change it.
func tokenHash(src []byte) string {
	h := sha256.New()
	tokens(src, func(tok token.Token, lit string) {
		h.Write([]byte(tok.String()))
		h.Write([]byte{0})
		h.Write([]byte(lit))
		h.Write([]byte{0})
	})
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// code returns the tokens of src on one line, for generated code: src can
// hold a line comment, which would hide the rest of the line. A space
// separates two words (identifiers, keywords, literals) and two operators
// (- -, not --), and follows a comma or a semicolon. A raw string that
// holds a line break is written with its value quoted, on one line.
func code(src []byte) string {
	var b strings.Builder
	word := func(t token.Token) bool { return t.IsLiteral() || t.IsKeyword() }
	op := func(t token.Token) bool {
		switch t {
		case token.LPAREN, token.RPAREN, token.LBRACK, token.RBRACK, token.LBRACE, token.RBRACE,
			token.COMMA, token.SEMICOLON, token.PERIOD:
			return false
		}
		return t.IsOperator()
	}
	prev := token.ILLEGAL
	tokens(src, func(tok token.Token, lit string) {
		if word(prev) && word(tok) || op(prev) && op(tok) || prev == token.COMMA || prev == token.SEMICOLON {
			b.WriteByte(' ')
		}
		switch {
		case lit == "":
			lit = tok.String()
		case tok == token.STRING && strings.Contains(lit, "\n"): // only a raw string has one
			v, _ := strconv.Unquote(lit) // a token of Go source; Unquote drops a raw string's CRs, as Go does
			lit = strconv.Quote(v)
		}
		b.WriteString(lit)
		prev = tok
	})
	return b.String()
}

// declHash hashes the file's declarations without the bodies of its
// functions (package clause, imports, types, constants, variables, and of
// each function its name, receiver and signature), and the whole file if it
// has a compiler directive (directivesHash). A function counts by what code
// that does not enter it can tell: a method set (a type assertion to an
// interface, reflection), a function value's type, and that there is one
// more init. Its body counts where it is entered (its scope's hash), and
// where it changes the order of initialization (InitOrderHash).
func (c *collector) declHash() string {
	h := sha256.New()
	h.Write([]byte(c.file.AST.Name.Name))
	for _, d := range c.file.AST.Decls {
		end := d.End()
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
			end = fd.Body.Lbrace
		}
		h.Write([]byte(tokenHash(c.file.Src[c.fileOff(d.Pos()):c.fileOff(end)])))
	}
	h.Write([]byte(directivesHash(c.file.AST, c.file.Src)))
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// InitOrderHash hashes the order in which pkg's package-level variables are
// initialized (go/types' InitOrder, which is the compiler's): each
// initializer by its file and its place among the file's initializers. The
// order follows from what the initializers refer to, through the bodies of
// the functions they name, called or not: an edit of a function that no
// test enters can change it, with every declaration besides as it was.
func InitOrderHash(pkg *Package) string {
	rel := map[*token.File]string{}
	for _, f := range pkg.Files {
		rel[pkg.Fset.File(f.AST.Pos())] = f.Rel
	}
	inFile := map[*token.File][]token.Pos{}
	for _, in := range pkg.Info.InitOrder {
		tf := pkg.Fset.File(in.Rhs.Pos())
		inFile[tf] = append(inFile[tf], in.Rhs.Pos())
	}
	for _, ps := range inFile {
		slices.Sort(ps)
	}
	var parts []string
	for _, in := range pkg.Info.InitOrder {
		tf := pkg.Fset.File(in.Rhs.Pos())
		i, _ := slices.BinarySearch(inFile[tf], in.Rhs.Pos())
		parts = append(parts, rel[tf], strconv.Itoa(i))
	}
	return hashKey(parts...)
}

// directivesHash hashes the source of file f as it is when it holds a
// compiler directive that binds to code or moves positions (//go:embed,
// //go:linkname, //go:noinline, ..., //line, /*line), which no token shows:
// what one applies to rests on the comments and blank lines around it (a
// //go:embed binds the next var past them) and on where code is (a //line
// counts the lines after it). A file with one counts by its bytes: any edit
// of it, a comment's too, makes the tests whose hashes take it run again.
// Otherwise it hashes the file's //go:build lines, which neither bind nor
// move anything (they come before the package clause) but set the language
// version the file is compiled with (//go:build go1.21: a loop variable
// shared by the iterations); "" for a file with none. //go:generate is for
// go generate alone: the compiler ignores it.
func directivesHash(f *ast.File, src []byte) string {
	var build []string
	for _, g := range f.Comments {
		for _, cm := range g.List {
			switch {
			case directive(cm.Text):
				sum := sha256.Sum256(src)
				return hex.EncodeToString(sum[:8])
			case cm.Text == "//go:build" || strings.HasPrefix(cm.Text, "//go:build "):
				build = append(build, cm.Text)
			}
		}
	}
	if build == nil {
		return ""
	}
	h := sha256.New()
	for _, b := range build {
		h.Write([]byte(b))
		h.Write([]byte{0})
	}
	return "build " + hex.EncodeToString(h.Sum(nil)[:8])
}

// directive reports whether comment text is a compiler directive that
// binds to code or moves positions. Where it starts on its line is not
// looked at: an indented one, which is no directive, counts too.
func directive(text string) bool {
	for _, d := range []string{"//go:build", "//go:generate"} {
		if text == d || strings.HasPrefix(text, d+" ") {
			return false
		}
	}
	return strings.HasPrefix(text, "//go:") || strings.HasPrefix(text, "//line ") || strings.HasPrefix(text, "/*line ")
}

// TokenHash is tokenHash for callers outside the package.
func TokenHash(src []byte) string { return tokenHash(src) }

package instrument

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/scanner"
	"go/token"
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

// declHash hashes the file's declarations other than functions (package
// clause, imports, types, constants and variables), and its compiler
// directives.
func (c *collector) declHash() string {
	h := sha256.New()
	h.Write([]byte(c.file.AST.Name.Name))
	for _, d := range c.file.AST.Decls {
		if _, ok := d.(*ast.FuncDecl); ok {
			continue
		}
		h.Write([]byte(tokenHash(c.file.Src[c.fileOff(d.Pos()):c.fileOff(d.End())])))
	}
	h.Write([]byte(directivesHash(c.file.AST, c.file.Src, c.fileOff)))
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// directivesHash hashes the compiler directives of file f (//go:embed,
// //line, /*line, //go:noinline, ...), which no token shows, each with the
// tokens of the code it comes before (on the line after a //, after a /*),
// what it applies to: which variable embeds which file, which lines a
// //line renumbers. Where that code is does not count.
func directivesHash(f *ast.File, src []byte, off func(token.Pos) int) string {
	h := sha256.New()
	for _, g := range f.Comments {
		for _, cm := range g.List {
			if !strings.HasPrefix(cm.Text, "//go:") && !strings.HasPrefix(cm.Text, "//line ") && !strings.HasPrefix(cm.Text, "/*line ") {
				continue
			}
			next := bytes.TrimLeft(src[off(cm.End()):], " \t\r\n")
			if i := bytes.IndexByte(next, '\n'); i >= 0 {
				next = next[:i]
			}
			h.Write([]byte(cm.Text))
			h.Write([]byte{0})
			h.Write([]byte(tokenHash(next)))
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// TokenHash is tokenHash for callers outside the package.
func TokenHash(src []byte) string { return tokenHash(src) }

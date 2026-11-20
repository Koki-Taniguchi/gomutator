package instrument

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/scanner"
	"go/token"
)

// tokenHash hashes the tokens of src, so that comments and formatting do not
// change it. Semicolons are skipped: whether one is inserted depends on line
// breaks.
func tokenHash(src []byte) string {
	h := sha256.New()
	fs := token.NewFileSet()
	f := fs.AddFile("", -1, len(src))
	var s scanner.Scanner
	s.Init(f, src, nil, 0)
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.SEMICOLON {
			continue // automatic semicolons depend on line breaks
		}
		h.Write([]byte(tok.String()))
		h.Write([]byte{0})
		h.Write([]byte(lit))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// declHash hashes the file's declarations other than functions (package
// clause, imports, types, constants and variables).
func (c *collector) declHash() string {
	h := sha256.New()
	h.Write([]byte(c.file.AST.Name.Name))
	for _, d := range c.file.AST.Decls {
		if _, ok := d.(*ast.FuncDecl); ok {
			continue
		}
		h.Write([]byte(tokenHash(c.file.Src[c.fileOff(d.Pos()):c.fileOff(d.End())])))
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// TokenHash is tokenHash for callers outside the package.
func TokenHash(src []byte) string { return tokenHash(src) }

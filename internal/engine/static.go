package engine

import (
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"

	"github.com/Koki-Taniguchi/gomutator/internal/instrument"
)

// staticTests returns the tests of binary b that can observe mutant m, which
// was reached outside any test (during package initialization): all of them,
// unless m is in the initializer of a variable that only its own package
// reads (instrument.Scope.Local). Then they are the tests that ran one of the
// variable's readers, provided that no reader ran during initialization (it
// could have copied the value elsewhere) and that no test file names one of
// the variables (a test could read it directly).
func (e *engine) staticTests(m *instrument.Mutant, b string, all []string) []string {
	bs := e.next.Binaries[b]
	if m == nil || bs == nil || bs.Scopes == nil {
		return all
	}
	sc, ok := e.scopes[m.Scope]
	if !ok || !sc.Local {
		return all
	}
	readers := map[string]bool{}
	for _, r := range sc.Readers {
		readers[r] = true
	}
	for _, s := range bs.Scopes {
		if readers[s] {
			return all
		}
	}
	words := e.testIdents(b)
	for _, v := range sc.Vars {
		if words[v] {
			return all
		}
	}
	var out []string
	for _, id := range all {
		for _, s := range e.next.Tests[id].Scopes {
			if readers[s] {
				out = append(out, id)
				break
			}
		}
	}
	return out
}

// testIdents returns the identifiers used in the test files of package ip.
func (e *engine) testIdents(ip string) map[string]bool {
	if w, ok := e.testWords[ip]; ok {
		return w
	}
	words := map[string]bool{}
	if d := e.pkgs[ip]; d != nil {
		for _, names := range [][]string{d.list.TestGoFiles, d.list.XTestGoFiles} {
			for _, n := range names {
				src, err := os.ReadFile(filepath.Join(d.list.Dir, n))
				if err != nil {
					continue
				}
				fset := token.NewFileSet()
				var s scanner.Scanner
				s.Init(fset.AddFile(n, -1, len(src)), src, nil, 0)
				for {
					_, tok, lit := s.Scan()
					if tok == token.EOF {
						break
					}
					if tok == token.IDENT {
						words[lit] = true
					}
				}
			}
		}
	}
	if e.testWords == nil {
		e.testWords = map[string]map[string]bool{}
	}
	e.testWords[ip] = words
	return words
}
